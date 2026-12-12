package imagearchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	json1 "encoding/json"
	"encoding/json/v2"
	"fmt"
	"io"
	"io/fs"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/distribution/reference"
)

type Image struct {
	ImageID      string   `json:"imageId"`
	OS           string   `json:"os"`
	Architecture string   `json:"architecture"`
	Variant      string   `json:"variant,omitempty"`
	Platform     string   `json:"platform"`
	Tags         []string `json:"tags"`
}

type tarMember struct{ offset, size int64 }
type layerSums struct{ raw, diff string }
type saveArchive struct {
	ctx                 context.Context
	file                io.ReaderAt
	members             map[string]tarMember
	metaLeft, layerLeft int64
	layers              map[string]layerSums
	configs             map[string]*saveImage
	tags                map[string]*saveImage
}

type saveImage struct {
	image       Image
	descriptors map[string]bool
	layers      []string
}

type cancelReader struct {
	ctx context.Context
	r   io.Reader
}

func (r cancelReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

func memberPath(s string) (string, error) {
	name := strings.TrimPrefix(s, "./")
	if name == "." || !fs.ValidPath(name) || len(name) > 4096 || strings.ContainsAny(name, "\\:\x00") || strings.IndexFunc(name, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return "", archiveError("镜像 tar 路径无效")
	}
	return name, nil
}

// The offset index refers only to regular files inside the original tar.
// Neither extraction nor following archive-provided links is necessary.
func (a *saveArchive) index(size int64) error {
	if size < 1024 || size > maxExpanded || size%512 != 0 {
		return archiveError("镜像 tar 大小无效或已截断")
	}
	src := io.NewSectionReader(a.file, 0, size)
	reader := tar.NewReader(src)
	seen := map[string]bool{}
	var payload int64
	for count := 0; ; count++ {
		if err := a.ctx.Err(); err != nil {
			return err
		}
		prior, _ := src.Seek(0, io.SeekCurrent)
		h, err := reader.Next()
		pos, _ := src.Seek(0, io.SeekCurrent)
		if err == io.EOF {
			if pos-prior-payload < 1024 {
				return archiveError("tar 结束标记不完整")
			}
			// Reject a second archive following the end marker.
			buf := make([]byte, 65536)
			for pos < size {
				if err := a.ctx.Err(); err != nil {
					return err
				}
				n, err := src.Read(buf)
				if n == 0 || (err != nil && err != io.EOF) || len(bytes.Trim(buf[:n], "\x00")) != 0 {
					return archiveError("tar 结束标记后包含附加内容")
				}
				pos += int64(n)
			}
			return nil
		}
		if err != nil || h.Size < 0 || h.Size > size-pos || count >= 20000 {
			return archiveError("镜像 tar 结构损坏、截断或成员过多")
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
			return archiveError("镜像 tar 仅支持普通文件和目录")
		}
		for k := range h.PAXRecords {
			if strings.HasPrefix(k, "GNU.sparse.") {
				return archiveError("不支持稀疏镜像归档")
			}
		}
		payload = 0
		name := h.Name
		if h.Typeflag == tar.TypeDir {
			if h.Size != 0 {
				return archiveError("tar 目录大小无效")
			}
			name = strings.TrimSuffix(name, "/")
			if name == "." {
				continue
			}
		}
		name, err = memberPath(name)
		if err != nil {
			return err
		}
		if seen[name] {
			return archiveError("镜像 tar 包含重复路径")
		}
		seen[name] = true
		if h.Typeflag == tar.TypeReg {
			a.members[name] = tarMember{pos, h.Size}
		}
		// Account for Next skipping this payload when checking the end marker.
		payload = h.Size
	}
}

func (a *saveArchive) metadata(name string, dst any) (string, error) {
	m, ok := a.members[name]
	if !ok || m.size <= 0 || m.size > 4<<20 || m.size > a.metaLeft {
		return "", archiveError("归档缺少镜像元数据或元数据过大")
	}
	a.metaLeft -= m.size
	raw := make([]byte, m.size)
	if _, err := a.file.ReadAt(raw, m.offset); err != nil {
		return "", err
	}
	// The Engine's legacy decoder matches fields case-insensitively.
	// Reject any document that would describe different images to it.
	legacy := reflect.New(reflect.TypeOf(dst).Elem()).Interface()
	if json.Unmarshal(raw, dst) != nil || json1.Unmarshal(raw, legacy) != nil || !reflect.DeepEqual(dst, legacy) {
		return "", archiveError("镜像元数据格式或字段无效")
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(raw)), nil
}

func (a *saveArchive) layer(name string) (layerSums, error) {
	if sums, ok := a.layers[name]; ok {
		return sums, nil
	}
	m, ok := a.members[name]
	if !ok || m.size == 0 {
		return layerSums{}, archiveError("清单引用的镜像层缺失或为空")
	}
	raw, diff := sha256.New(), sha256.New()
	src := io.NewSectionReader(a.file, m.offset, m.size)
	var prefix [2]byte
	_, _ = src.ReadAt(prefix[:], 0)
	var stream io.Reader = io.TeeReader(src, raw)
	if prefix == [2]byte{0x1f, 0x8b} {
		compressed, err := gzip.NewReader(stream)
		if err != nil {
			return layerSums{}, archiveError("镜像层 gzip 无效")
		}
		defer compressed.Close()
		stream = compressed
	}
	n, err := io.Copy(diff, io.LimitReader(cancelReader{a.ctx, stream}, a.layerLeft+1))
	if err != nil || n > a.layerLeft {
		return layerSums{}, archiveError("镜像层损坏或展开内容过大")
	}
	a.layerLeft -= n
	sums := layerSums{"sha256:" + hex.EncodeToString(raw.Sum(nil)), "sha256:" + hex.EncodeToString(diff.Sum(nil))}
	a.layers[name] = sums
	return sums, nil
}

func blobName(id string) string { return "blobs/sha256/" + strings.TrimPrefix(id, "sha256:") }
func canonicalTag(s string) (string, error) {
	n, err := reference.ParseNormalizedNamed(s)
	_, tag := n.(reference.Tagged)
	_, digest := n.(reference.Digested)
	if err != nil || !tag || digest || len(s) > 512 || immutableID.MatchString(s) {
		return "", archiveError("镜像归档需使用明确的仓库和标签")
	}
	if path, ok := strings.CutPrefix(n.String(), "registry-1.docker.io/"); ok {
		return "docker.io/" + path, nil
	}
	return n.String(), nil
}

var platformPart = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,31}$`)

type saveManifest struct {
	Config   string
	Layers   []string
	RepoTags []string
}

type saveConfig struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant"`
	RootFS       struct {
		Type    string   `json:"type"`
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
}

func (a *saveArchive) readImage(spec saveManifest) (*saveImage, error) {
	name, err := memberPath(spec.Config)
	if err != nil {
		return nil, err
	}
	var cfg saveConfig
	id, err := a.metadata(name, &cfg)
	if err != nil {
		return nil, err
	}
	if name != blobName(id) && name != id[7:]+".json" {
		return nil, archiveError("镜像配置内容与镜像 ID 不一致")
	}
	if !platformPart.MatchString(cfg.OS) || !platformPart.MatchString(cfg.Architecture) || cfg.Variant != "" && !platformPart.MatchString(cfg.Variant) {
		return nil, archiveError("镜像缺少有效的操作系统或架构")
	}
	if cfg.RootFS.Type != "layers" || len(spec.Layers) != len(cfg.RootFS.DiffIDs) || len(spec.Layers) > 512 || len(spec.RepoTags) > 256 {
		return nil, archiveError("镜像根文件系统、层数或标签数无效")
	}
	for i, s := range spec.Layers {
		layer, err := memberPath(s)
		if err != nil {
			return nil, err
		}
		sums, err := a.layer(layer)
		if err != nil {
			return nil, err
		}
		if sums.diff != cfg.RootFS.DiffIDs[i] || (strings.HasPrefix(layer, "blobs/") && layer != blobName(sums.raw)) {
			return nil, archiveError("镜像层与 SHA-256 摘要不一致")
		}
		spec.Layers[i] = layer
	}
	entry := a.configs[id]
	if entry == nil {
		platform := cfg.OS + "/" + cfg.Architecture
		if cfg.Variant != "" {
			platform += "/" + cfg.Variant
		}
		entry = &saveImage{image: Image{ImageID: id, OS: cfg.OS, Architecture: cfg.Architecture, Variant: cfg.Variant, Platform: platform, Tags: []string{}}, layers: spec.Layers}
		a.configs[id] = entry
	} else if !slices.Equal(entry.layers, spec.Layers) {
		return nil, archiveError("同一镜像的归档层引用不一致")
	}
	for _, tag := range spec.RepoTags {
		k, err := canonicalTag(tag)
		if err != nil {
			return nil, err
		}
		if other := a.tags[k]; other != nil && other != entry {
			return nil, archiveError("同一标签指向多个镜像，请按单一目标架构重新导出")
		}
		if a.tags[k] == nil {
			a.tags[k] = entry
			entry.image.Tags = append(entry.image.Tags, tag)
		}
		if len(a.tags) > 1024 {
			return nil, archiveError("归档镜像标签过多")
		}
	}
	return entry, nil
}

func InspectSave(ctx context.Context, file io.ReaderAt, size int64) ([]Image, error) {
	return inspectSave(ctx, file, size, nil)
}
func inspectSave(ctx context.Context, file io.ReaderAt, size int64, check func(*saveArchive) error) ([]Image, error) {
	a := saveArchive{ctx: ctx, file: file, metaLeft: 16 << 20, layerLeft: maxExpanded, members: map[string]tarMember{}, layers: map[string]layerSums{}, configs: map[string]*saveImage{}, tags: map[string]*saveImage{}}
	if err := a.index(size); err != nil {
		return nil, err
	}
	var manifest []saveManifest
	if _, err := a.metadata("manifest.json", &manifest); err != nil {
		return nil, err
	}
	if len(manifest) == 0 || len(manifest) > 100 {
		return nil, archiveError("每个归档需包含 1 至 100 个镜像条目")
	}
	var ordered []*saveImage
	for _, spec := range manifest {
		item, err := a.readImage(spec)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(ordered, item) {
			ordered = append(ordered, item)
		}
	}
	if err := a.verifyIndexes(); err != nil {
		return nil, err
	}
	if check != nil {
		if err := check(&a); err != nil {
			return nil, err
		}
	}
	out := make([]Image, len(ordered))
	for i, item := range ordered {
		out[i] = item.image
	}
	return out, nil
}
