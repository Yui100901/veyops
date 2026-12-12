package control

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

const imagePreviewPath = "images/servers/{id}/imports/preview"
const imageUploadLimit = imagearchive.MaxUpload

func (a *API) SweepImagePreviews(ctx context.Context, at int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return imagearchive.Sweep(taskLogDir(), time.UnixMilli(at))
}

type imagePlatform struct{ os, arch, variant string }

func imageEnginePlatform(ctx context.Context, c *client.Client) (imagePlatform, error) {
	v, err := c.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		return imagePlatform{}, err
	}
	if v.Os == "" || v.Arch == "" {
		return imagePlatform{}, reject(502, "目标 Docker 引擎未返回平台信息")
	}
	p := imagePlatform{os: v.Os, arch: v.Arch}
	if v.Arch == "arm" {
		info, err := c.Info(ctx, client.InfoOptions{})
		if err != nil {
			return p, err
		}
		if match := regexp.MustCompile(`^armv([5-8])`).FindStringSubmatch(info.Info.Architecture); match != nil {
			p.variant = "v" + match[1]
		}
	}
	return p, nil
}
func (p imagePlatform) supports(im archivedImage) bool {
	return im.OS == p.os && im.Architecture == p.arch && supportsVariant(p.arch, im.Variant, p.variant)
}
func (p imagePlatform) name() string { return strings.TrimSuffix(p.os+"/"+p.arch+"/"+p.variant, "/") }

type importTicket struct {
	Archive          uploadManifest
	Engine, Endpoint string
	ExpiresAt        int64
}
type importAssessment struct {
	engine, platform string
	issues           []string
}

func (q *request) assessImport(t sshTarget, archive uploadManifest) (importAssessment, error) {
	result := importAssessment{issues: []string{}}
	ctx, cancel := context.WithTimeout(q.Context(), 30*time.Second)
	defer cancel()
	r := *q
	r.Request = q.Request.WithContext(ctx)
	err := r.runtimeDocker(t, "无法核对目标 Docker 平台", func(c *client.Client, engine string) error {
		p, err := imageEnginePlatform(ctx, c)
		if err != nil {
			return err
		}
		result.engine, result.platform = engine, p.name()
		for _, im := range archive.Images {
			if !p.supports(im) {
				result.issues = append(result.issues, im.Platform+" 与目标平台 "+p.name()+" 不兼容")
			}
			for _, tag := range im.Tags {
				got, err := inspectOptional(ctx, c, tag)
				if err != nil {
					return err
				}
				if got.ID != "" && got.ID != im.ImageID {
					result.issues = append(result.issues, tag+" 已指向其他镜像")
					continue
				}
				if err := r.imageWritable(t.ID, tag, got); err != nil {
					var reason imageConflict
					if !errors.As(err, &reason) {
						return err
					}
					result.issues = append(result.issues, tag+" 受已登记产物保护")
				}
			}
		}
		return nil
	})
	result.issues = distinct(result.issues)
	return result, err
}

func (q *request) previewImageImport() (any, error) {
	if _, err := resourceParam(q, "id"); err != nil {
		return nil, err
	}
	kind, _, err := mime.ParseMediaType(q.Header.Get("Content-Type"))
	encoding := q.Header.Get("Content-Encoding")
	if err != nil || kind != "application/octet-stream" || encoding != "" && !strings.EqualFold(encoding, "identity") {
		return nil, reject(415, "请以二进制文件上传 Docker 镜像归档")
	}
	if q.ContentLength > imageUploadLimit {
		return nil, reject(413, "镜像归档超过 2 GiB")
	}
	if q.api.Vault == nil {
		return nil, reject(503, "未配置平台凭据密钥")
	}
	t, err := q.dockerTarget()
	if err != nil {
		return nil, err
	}
	select {
	case q.api.archiveSlots <- struct{}{}:
		defer func() { <-q.api.archiveSlots }()
	default:
		return nil, reject(503, "已有归档正在校验，请稍后重试")
	}
	dir := taskLogDir()
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	free, err := tempFreeBytes(q.Context(), dir)
	if err != nil {
		return nil, reject(503, "无法确认临时空间")
	}
	id := uuid.NewString()
	archive, err := imagearchive.Receive(q.Context(), dir, id, q.Body, (free-mediaFreeReserve)/int64(cap(q.api.archiveSlots)))
	if err != nil {
		var large *http.MaxBytesError
		switch {
		case errors.As(err, &large), errors.Is(err, imagearchive.ErrTooLarge):
			return nil, reject(413, "镜像归档超过 2 GiB")
		case errors.Is(err, imagearchive.ErrSpace), errors.Is(err, syscall.ENOSPC):
			return nil, reject(507, "镜像暂存空间不足")
		case errors.Is(err, imagearchive.ErrFull):
			return nil, reject(503, "暂存的镜像预览已满，请稍后重试")
		default:
			return nil, reject(400, imagearchive.ImportFailure(err))
		}
	}
	keep := false
	defer func() {
		if !keep {
			imagearchive.Release(dir, id)
		}
	}()
	// An upload can take minutes. A revoked session or rotated credential
	// must be rejected before contacting the selected daemon.
	if err = q.authorize(operator, false); err != nil {
		return nil, err
	}
	if err = q.verifyDocker(t); err != nil {
		return nil, err
	}
	a, err := q.assessImport(t, archive)
	if err != nil {
		return nil, err
	}
	if err = q.authorize(operator, false); err != nil {
		return nil, err
	}
	if err = q.verifyDocker(t); err != nil {
		return nil, err
	}
	ticket := importTicket{archive, a.engine, dockerEndpoint(t), now() + imagearchive.PreviewLifetime.Milliseconds()}
	sealed, err := q.api.Vault.SealBound(q.importKey(t.ID, id), encode(ticket))
	if err != nil {
		return nil, err
	}
	if err = imagearchive.SaveTicket(dir, id, sealed); err != nil {
		return nil, err
	}
	keep = true
	return object{"uploadId": id, "checksum": archive.Checksum, "sizeBytes": archive.SizeBytes, "images": archive.Images, "expiresAt": ticket.ExpiresAt,
		"engineId": a.engine, "targetPlatform": a.platform, "issues": a.issues, "canImport": len(a.issues) == 0}, nil
}

func (q *request) importKey(server, id string) string {
	return "image-import:" + q.user.ID + ":" + server + ":" + id
}

func (q *request) existingImport(key string) (object, error) {
	rows, err := q.rows("select id,name,deleted_at from tasks where task_type='IMAGE_OPERATION' and created_by=? and idempotency_key=?", q.user.ID, key)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	if rows[0]["deleted_at"] != nil {
		return nil, reject(410, "此次导入任务已删除，请重新上传归档")
	}
	return object{"tasks": []object{selectFields(rows[0], "id", "name")}}, nil
}

func (q *request) confirmImageImport() (any, error) {
	server, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	id, err := resourceParam(q, "upload")
	if err != nil {
		return nil, err
	}
	if _, err = q.body(); err != nil {
		return nil, err
	}
	key := q.importKey(server, id)
	if prior, err := q.existingImport(key); err != nil || prior != nil {
		return prior, err
	}
	if q.api.Vault == nil {
		return nil, reject(503, "未配置平台凭据密钥")
	}
	dir := taskLogDir()
	data, undo, err := q.admitImport(dir, id, key)
	if err == nil {
		imagearchive.Release(dir, id)
		return data, nil
	}
	// A concurrent request may have committed and removed the ticket, or
	// the database may have committed without returning an acknowledgement.
	// Only unlink the task archive if absence is certain.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(q.Context()), 5*time.Second)
	defer cancel()
	check := *q
	check.Request = q.Request.WithContext(ctx)
	prior, readErr := check.existingImport(key)
	if readErr == nil && prior == nil && undo != nil {
		undo()
	}
	if authErr := check.authorize(operator, false); authErr != nil {
		return nil, authErr
	}
	if prior != nil || readErr != nil {
		return prior, readErr
	}
	return nil, err
}

func (q *request) admitImport(dir, id, key string) (any, func(), error) {
	missing := reject(404, "镜像预览不存在或已过期")
	sealed, err := imagearchive.Ticket(dir, id)
	if err != nil {
		return nil, nil, missing
	}
	raw, err := q.api.Vault.OpenBound(key, sealed, 1<<20)
	var ticket importTicket
	if err != nil || json.Unmarshal([]byte(raw), &ticket) != nil || len(ticket.Archive.Images) == 0 {
		return nil, nil, missing
	}
	expired := reject(410, "镜像预览已过期，请重新上传")
	if ticket.ExpiresAt <= now() {
		return nil, nil, expired
	}
	t, err := q.dockerTarget()
	if err != nil {
		return nil, nil, err
	}
	if ticket.Endpoint != dockerEndpoint(t) {
		return nil, nil, reject(409, "预览时的服务器或凭据已变化")
	}
	archive := ticket.Archive
	verified, err := imagearchive.Verify(q.Context(), dir, id, archive)
	if err != nil {
		return nil, nil, reject(409, "归档已变化，请重新上传")
	}
	if err = q.authorize(operator, false); err != nil {
		return nil, nil, err
	}
	if err = q.verifyDocker(t); err != nil {
		return nil, nil, err
	}
	a, err := q.assessImport(t, archive)
	if err != nil {
		return nil, nil, err
	}
	if ticket.Engine == "" || ticket.Engine != a.engine {
		return nil, nil, reject(409, "预览时的 Docker 引擎已变化")
	}
	if len(a.issues) > 0 {
		return nil, nil, reject(409, a.issues[0])
	}
	var undo func()
	data, err := q.write(operator, false, func(q *request) (any, error) {
		if _, e := q.checkedImageTargets([]sshTarget{t}, true); e != nil {
			return nil, e
		}
		if saved, e := q.existingImport(key); e != nil || saved != nil {
			return saved, e
		}
		if ticket.ExpiresAt <= now() {
			return nil, expired
		}
		first := archive.Images[0]
		ref := first.ImageID
		if len(first.Tags) > 0 {
			ref = first.Tags[0]
		}
		op := object{"operation": "IMPORT", "archive": archive, "imageId": first.ImageID, "reference": ref, "engineIds": map[string]string{t.ID: a.engine}}
		task, e := q.enqueueImage(op, []sshTarget{t}, []string{t.ID}, key)
		if e != nil {
			return nil, e
		}
		var logKey string
		if e = q.row("select log_file_key from tasks where id=?", task["id"]).Scan(&logKey); e != nil {
			return nil, e
		}
		undo, e = imagearchive.Retain(dir, id, field(task, "id"), logKey, verified)
		if e != nil {
			return nil, reject(409, "无法保留已核验的归档，请重新上传")
		}
		return object{"tasks": []object{selectFields(task, "id", "name")}}, nil
	})
	return data, undo, err
}
