// Package imagearchive streams Engine archives into the existing task download store.
package imagearchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

const MaxFile int64 = 1 << 30
const maxExpanded int64 = 8 << 30

var logPattern = regexp.MustCompile(`^logs/[0-9]{4}/(0[1-9]|1[012])/[0-9a-f-]{36}\.log$`)
var immutableID = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

type Evidence struct {
	ImageID  string `json:"imageId"`
	EngineID string `json:"engineId"`
	Config   string `json:"configDigest"`
	Platform string `json:"platform"`
	Checksum string `json:"checksum"`
	Bytes    int64  `json:"sizeBytes"`
}

func taskFolder(dir, id, key string) (*os.Root, error) {
	if u, e := uuid.Parse(id); e != nil || u.String() != id || !logPattern.MatchString(key) || path.Base(key) != id+".log" {
		return nil, archiveError("镜像任务路径无效")
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return nil, e
	}
	for _, part := range strings.Split(path.Dir(key), "/") {
		if e = root.Mkdir(part, 0700); e != nil && !errors.Is(e, fs.ErrExist) {
			root.Close()
			return nil, e
		}
		s, e := root.Lstat(part)
		if e != nil || !s.IsDir() {
			root.Close()
			return nil, archiveError("镜像任务目录无效")
		}
		sub, e := root.OpenRoot(part)
		root.Close()
		if e != nil {
			return nil, e
		}
		root = sub
	}
	return root, nil
}

type cappedWriter struct {
	w io.Writer
	n int64
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > MaxFile-w.n {
		return 0, archiveError("压缩归档超过 1 GiB")
	}
	n, e := w.w.Write(p)
	w.n += int64(n)
	return n, e
}

// Read the manifest and the referred config and layer names as the same bytes go
// into gzip. Moby uses config IDs or manifest/index IDs depending on the store.
func inspectStream(src io.Reader, dst io.Writer) (string, error) {
	limited := &io.LimitedReader{R: src, N: maxExpanded + 1}
	stream := io.TeeReader(limited, dst)
	tr := tar.NewReader(stream)
	files := map[string]string{}
	var manifest []images.ArchiveManifest
	for {
		before := limited.N
		h, e := tr.Next()
		if e == io.EOF {
			if before-limited.N < 1024 {
				return "", archiveError("归档截断或损坏")
			}
			break
		}
		if e != nil {
			return "", errors.Join(archiveError("归档截断或损坏"), e)
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA {
			continue
		}
		name := strings.TrimPrefix(h.Name, "./")
		if !fs.ValidPath(name) || len(files) >= 16384 {
			return "", archiveError("镜像归档文件清单无效")
		}
		if _, exists := files[name]; exists {
			return "", archiveError("镜像归档包含重复路径")
		}
		files[name] = ""
		switch {
		case name == "manifest.json":
			if h.Size > 1<<20 {
				return "", archiveError("镜像归档清单过大")
			}
			b, e := io.ReadAll(tr)
			if e != nil || json.Unmarshal(b, &manifest) != nil {
				return "", archiveError("镜像归档清单无效")
			}
		case strings.HasSuffix(name, ".json") || strings.HasPrefix(name, "blobs/sha256/"):
			hash := sha256.New()
			if _, e = io.Copy(hash, tr); e != nil {
				return "", e
			}
			sum := hex.EncodeToString(hash.Sum(nil))
			if strings.HasPrefix(name, "blobs/sha256/") && name != "blobs/sha256/"+sum {
				return "", archiveError("镜像归档内容与 blob 摘要不一致")
			}
			files[name] = "sha256:" + sum
		default:
			if _, e = io.Copy(io.Discard, tr); e != nil {
				return "", errors.Join(archiveError("归档截断或损坏"), e)
			}
		}
	}
	// Docker tar writers can pad the archive to a blocking factor. Reject hidden
	// stream errors and non-padding bytes after the end-of-archive marker.
	var padding [8192]byte
	for {
		n, e := stream.Read(padding[:])
		if len(bytes.Trim(padding[:n], "\x00")) > 0 {
			return "", archiveError("镜像归档尾部包含异常数据")
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			return "", e
		}
	}
	if limited.N <= 0 {
		return "", archiveError("镜像归档解压后超过 8 GiB")
	}
	if len(manifest) != 1 {
		return "", archiveError("归档未包含选定平台的唯一镜像")
	}
	m := manifest[0]
	cfg := files[m.Config]
	if !immutableID.MatchString(cfg) || (m.Config != strings.TrimPrefix(cfg, "sha256:")+".json" && m.Config != "blobs/sha256/"+strings.TrimPrefix(cfg, "sha256:")) {
		return "", archiveError("镜像归档配置摘要不匹配")
	}
	for _, l := range m.Layers {
		if _, ok := files[l]; !ok {
			return "", archiveError("镜像归档缺少镜像层")
		}
	}
	return cfg, nil
}

// ExportDownload saves by immutable ID. The caller's guard fences publication
// against cancellation, loss of the task lease and changes to server identity.
func ExportDownload(ctx context.Context, c *client.Client, dir, id, key, engineID, ref, imageID string, guard func(context.Context) error) (Evidence, error) {
	root, e := taskFolder(dir, id, key)
	if e != nil {
		return Evidence{}, e
	}
	defer root.Close()
	return exportInto(ctx, c, root, path.Base(key)+".image.tar.gz", engineID, ref, imageID, guard)
}

// ExportArtifact pins a new archive to the build run, outside task-log retention.
func ExportArtifact(ctx context.Context, c *client.Client, root *os.Root, run, engineID, ref, imageID string, guard func(context.Context) error) (Evidence, error) {
	if id, e := uuid.Parse(run); e != nil || id.String() != run {
		return Evidence{}, os.ErrInvalid
	}
	return exportInto(ctx, c, root, run+".tar.gz", engineID, ref, imageID, guard)
}

func exportInto(ctx context.Context, c *client.Client, root *os.Root, name, engineID, ref, imageID string, guard func(context.Context) error) (Evidence, error) {
	var result Evidence
	if !immutableID.MatchString(imageID) || ref == "" || engineID == "" {
		return result, archiveError("来源镜像身份不完整")
	}
	classicStore := false
	identity := func() (oci.Platform, error) {
		info, e := c.Info(ctx, client.InfoOptions{})
		if e != nil {
			return oci.Platform{}, archiveError("无法核查来源 Docker 引擎")
		}
		if info.Info.ID != engineID {
			return oci.Platform{}, archiveError("来源 Docker 引擎已变化")
		}
		im, e := c.ImageInspect(ctx, ref)
		if e != nil || im.ID != imageID || im.Os == "" || im.Architecture == "" {
			return oci.Platform{}, archiveError("来源镜像或标记已变化")
		}
		classicStore = im.Descriptor == nil
		return oci.Platform{OS: im.Os, Architecture: im.Architecture, Variant: im.Variant}, nil
	}
	p, e := identity()
	if e != nil {
		return result, e
	}
	temp := name + ".part"
	f, e := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return result, e
	}
	defer root.Remove(temp)
	defer f.Close()
	body, e := (images.Engine{Client: c}).OpenSave(ctx, []string{imageID}, p)
	if e != nil {
		return result, archiveError("Docker 引擎无法导出选定平台的镜像")
	}
	hash := sha256.New()
	w := &cappedWriter{w: io.MultiWriter(f, hash)}
	gz := gzip.NewWriter(w)
	cfg, e := inspectStream(body, gz)
	if e = errors.Join(e, body.Close(), gz.Close()); e != nil {
		return result, e
	}
	if classicStore && cfg != imageID {
		return result, archiveError("归档配置与来源镜像 ID 不匹配")
	}
	if e = f.Sync(); e != nil {
		return result, e
	}
	if e = f.Close(); e != nil {
		return result, e
	}
	after, e := identity()
	if e != nil {
		return result, e
	}
	if after.OS != p.OS || after.Architecture != p.Architecture || after.Variant != p.Variant {
		return result, archiveError("来源镜像平台已变化")
	}
	if e = guard(ctx); e != nil {
		return result, e
	}
	if e = root.Link(temp, name); e != nil {
		return result, archiveError("无法发布归档，目标可能已存在")
	}
	platform := p.OS + "/" + p.Architecture
	if p.Variant != "" {
		platform += "/" + p.Variant
	}
	return Evidence{ImageID: imageID, EngineID: engineID, Config: cfg, Platform: platform, Checksum: hex.EncodeToString(hash.Sum(nil)), Bytes: w.n}, nil
}

// FailureMessage excludes filesystem paths, transport details and credentials.
func FailureMessage(err error) string {
	var e archiveError
	if errors.As(err, &e) {
		return string(e)
	}
	return "镜像导出中断，未能确认归档"
}

type archiveError string

func (e archiveError) Error() string { return string(e) }
