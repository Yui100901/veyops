package control

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/go-chi/chi/v5"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

const archiveLimit int64 = 2 << 30 // Also accepted by the existing offline import path.
var errArchiveLimit = errors.New("镜像归档超过 2 GiB")

type cappedArchive struct {
	dst       io.Writer
	remaining int64
}

func (w *cappedArchive) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errArchiveLimit
	}
	n, e := w.dst.Write(p)
	w.remaining -= int64(n)
	return n, e
}

type imageArchive struct {
	file    *os.File
	name    string
	size    int64
	result  images.ExportResult
	release func()
}

func (f *imageArchive) send(w http.ResponseWriter) {
	defer f.release()
	defer os.Remove(f.file.Name())
	defer f.file.Close()
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Content-Length", fmt.Sprint(f.size))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", f.name))
	w.Header().Set("X-Image-ID", f.result.ImageID.String())
	w.Header().Set("X-Manifest-Digest", f.result.ManifestDigest.String())
	w.Header().Set("X-Reference-Digest", f.result.ReferenceDigest.String())
	_, _ = io.Copy(w, f.file)
}
func (q *request) exportRegistryArchive() (any, error) {
	fields, e := url.ParseQuery(string(q.raw))
	if e != nil || len(fields) != 3 {
		return nil, reject(400, "请选择镜像库、标签和目标平台")
	}
	for _, key := range []string{"repository", "tag", "platform"} {
		if len(fields[key]) != 1 {
			return nil, reject(400, "导出参数无效")
		}
	}
	repo, tag, platform := fields.Get("repository"), fields.Get("tag"), fields.Get("platform")
	parts := strings.Split(platform, "/")
	if !registryapi.ValidName(repo, false) || !registryapi.ValidName(tag, true) || len(parts) < 2 || len(parts) > 3 {
		return nil, reject(400, "镜像或平台无效")
	}
	for _, p := range parts {
		if len(p) > 32 || !registryapi.ValidName(p, true) {
			return nil, reject(400, "平台无效")
		}
	}
	target := oci.Platform{OS: parts[0], Architecture: parts[1]}
	if len(parts) == 3 {
		target.Variant = parts[2]
	}
	select {
	case q.api.archiveSlots <- struct{}{}:
	default:
		return nil, reject(429, "正在导出其他镜像，请稍后重试")
	}
	handedOff := false
	release := func() { <-q.api.archiveSlots }
	defer func() {
		if !handedOff {
			release()
		}
	}()
	id := chi.URLParam(q.Request, "id")
	row, e := q.registryRow(id, false)
	if e != nil {
		return nil, e
	}
	user, pass, e := q.registryLogin(row)
	if e != nil {
		return nil, e
	}
	address := field(row, "registry_url")
	c, e := registryapi.Distribution(address, user, pass, repo, q.api.RegistryTransport)
	if e != nil {
		return nil, reject(400, "Registry 连接配置无效")
	}
	f, e := os.CreateTemp("", "veyops-registry-*.tar")
	if e != nil {
		return nil, e
	}
	defer func() {
		if !handedOff {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	ctx, cancel := context.WithTimeout(q.Context(), 15*time.Minute)
	defer cancel()
	ref := address + "/" + repo + ":" + tag
	result, e := c.Export(ctx, repo, tag, ref, &cappedArchive{f, archiveLimit}, images.ExportOptions{Platform: target, MaxExpanded: archiveLimit, MaxDownload: archiveLimit})
	if e != nil {
		return nil, archiveFailure(e)
	}
	size, e := f.Seek(0, io.SeekCurrent)
	if e != nil {
		return nil, e
	}
	if _, e = f.Seek(0, io.SeekStart); e != nil {
		return nil, e
	}
	_, e = q.write(operator, false, func(q *request) (any, error) {
		current, e := q.registryRow(id, true)
		if e != nil {
			return nil, e
		}
		if current["cache_revision"] != row["cache_revision"] {
			return nil, reject(409, "Registry 连接已变更，请重新导出")
		}
		return nil, q.audit("registry.archive.export", "registry", id, object{"reference": ref, "platform": platform, "imageId": result.ImageID, "manifestDigest": result.ManifestDigest, "referenceDigest": result.ReferenceDigest, "bytes": size})
	})
	if e != nil {
		return nil, e
	}
	// Keep the slot until delivery completes so slow clients cannot accumulate archives.
	handedOff = true
	return &imageArchive{f, "image-" + tag + ".tar", size, result, release}, nil
}

// SDK errors may include a private storage URL. Map them to public failure categories.
func archiveFailure(e error) error {
	msg := e.Error()
	var status *images.StatusError
	switch {
	case errors.Is(e, context.DeadlineExceeded):
		return reject(504, "镜像导出超时")
	case errors.Is(e, syscall.ENOSPC):
		return reject(507, "临时目录空间不足")
	case errors.Is(e, errArchiveLimit) || strings.Contains(msg, "compressed download limit") || strings.Contains(msg, "expanded layer limit"):
		return reject(413, errArchiveLimit.Error())
	case errors.Is(e, io.ErrUnexpectedEOF) || strings.Contains(msg, "invalid resume range"):
		return reject(502, "仓库返回了截断的镜像数据或无效的续传范围")
	case strings.Contains(msg, "digest mismatch") || strings.Contains(msg, "校验失败"):
		return reject(502, "镜像内容与清单记录的大小或摘要不一致")
	case strings.Contains(msg, "platform") || strings.Contains(msg, "匹配的平台"):
		return reject(422, "镜像缺少所选平台，或配置与所选架构不一致")
	case errors.As(e, &status) && status.Status == 404:
		return reject(404, "镜像引用或镜像层已不存在")
	case strings.Contains(msg, "authentication failed") || (status != nil && (status.Status == 401 || status.Status == 403)):
		return reject(502, "Registry 拒绝读取镜像，请核对凭据与仓库权限")
	default:
		return reject(502, "无法完成归档，请核对 Registry 连接、证书和镜像格式")
	}
}
