package imagearchive

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/moby/moby/client"
)

type SetImage struct {
	Reference string   `json:"reference"`
	ID        string   `json:"id"`
	Platform  string   `json:"platform"`
	Sources   []string `json:"sources"`
}
type ImageSet struct {
	Engine string     `json:"engine"`
	Images []SetImage `json:"images"`
}

func PlanSet(ctx context.Context, c *client.Client, engine string, refs []string) (ImageSet, error) {
	p := ImageSet{Engine: engine}
	if engine == "" || len(refs) == 0 || len(refs) > 40 {
		return p, archiveError("镜像集来源或数量无效")
	}
	seen := map[string]bool{}
	for _, ref := range refs {
		k, err := canonicalTag(ref)
		if err != nil {
			return p, err
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		im, err := c.ImageInspect(ctx, ref)
		if err != nil || !immutableID.MatchString(im.ID) || !platformPart.MatchString(im.Os) || !platformPart.MatchString(im.Architecture) {
			return p, archiveError("镜像不存在或架构无法核实")
		}
		from := append([]string{}, im.RepoDigests...)
		slices.Sort(from)
		p.Images = append(p.Images, SetImage{ref, im.ID, strings.TrimSuffix(im.Os+"/"+im.Architecture+"/"+im.Variant, "/"), from})
	}
	return p, nil
}

func (p ImageSet) verify(a *saveArchive) error {
	if len(a.tags) != len(p.Images) {
		return archiveError("归档包含未选择的标签或缺少标签")
	}
	configs := map[string]bool{}
	for _, v := range p.Images {
		k, err := canonicalTag(v.Reference)
		im := a.tags[k]
		if err != nil || im == nil || im.image.Platform != v.Platform || im.image.ImageID != v.ID && !im.descriptors[v.ID] {
			return archiveError("归档标签、镜像身份或平台与预检不一致")
		}
		configs[im.image.ImageID] = true
	}
	if len(configs) != len(a.configs) {
		return archiveError("归档中还有未选择的镜像")
	}
	return nil
}

// ExportSet stages Docker-save once. Only the exact tags, config IDs (or
// verified OCI descriptors) and platforms reviewed by the operator may be
// published, even if the daemon retags an image during export.
func (p ImageSet) Export(ctx context.Context, c *client.Client, dir, id, key string, guard func(context.Context) error) (string, error) {
	var refs []string
	for _, v := range p.Images {
		refs = append(refs, v.Reference)
	}
	verify := func() error {
		live, err := PlanSet(ctx, c, p.Engine, refs)
		if err != nil || !slices.EqualFunc(p.Images, live.Images, func(a, b SetImage) bool {
			return a.Reference == b.Reference && a.ID == b.ID && a.Platform == b.Platform && slices.Equal(a.Sources, b.Sources)
		}) {
			return archiveError("镜像集来源或标签已变化")
		}
		return guard(ctx)
	}
	if err := verify(); err != nil {
		return "", err
	}
	root, err := taskFolder(dir, id, key)
	if err != nil {
		return "", err
	}
	defer root.Close()
	name := path.Base(key) + ".image.tar.gz"
	raw, err := root.OpenFile(name+".raw", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(name + ".raw")
	defer raw.Close()
	stream, err := (images.Engine{Client: c}).OpenSave(ctx, refs)
	if err != nil {
		return "", archiveError("无法导出所选镜像集")
	}
	n, err := io.Copy(raw, io.LimitReader(cancelReader{ctx, stream}, maxExpanded+1))
	if err = errors.Join(err, stream.Close()); err != nil {
		return "", err
	}
	if n > maxExpanded {
		return "", archiveError("镜像集超过解压上限")
	}
	if _, err = inspectSave(ctx, raw, n, p.verify); err != nil {
		return "", err
	}
	temp := name + ".part"
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(temp)
	defer file.Close()
	h := sha256.New()
	gz := gzip.NewWriter(&cappedWriter{w: io.MultiWriter(file, h)})
	_, err = io.Copy(gz, cancelReader{ctx, io.NewSectionReader(raw, 0, n)})
	if err = errors.Join(err, gz.Close(), file.Sync(), file.Close()); err != nil {
		return "", err
	}
	if err = verify(); err != nil {
		return "", err
	}
	if err = root.Link(temp, name); err != nil {
		return "", archiveError("无法发布镜像集，文件可能已存在")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
