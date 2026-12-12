package imagearchive

import (
	"strings"

	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

type indexVerifier struct {
	archive *saveArchive
	blobs   map[string]indexDocument
	seen    map[string]bool
	visits  int
}

type indexDocument struct {
	SchemaVersion int              `json:"schemaVersion"`
	MediaType     string           `json:"mediaType"`
	Manifests     []oci.Descriptor `json:"manifests"`
	Config        oci.Descriptor   `json:"config"`
	Layers        []oci.Descriptor `json:"layers"`
}

func (a *saveArchive) verifyIndexes() error {
	if _, ok := a.members["repositories"]; ok {
		var repos map[string]map[string]string
		if _, err := a.metadata("repositories", &repos); err != nil {
			return err
		}
		if repos == nil {
			return archiveError("repositories 不是对象")
		}
		for repo, tags := range repos {
			for tag, layer := range tags {
				key, err := canonicalTag(repo + ":" + tag)
				item := a.tags[key]
				if err != nil || !immutableID.MatchString("sha256:"+layer) || item == nil || len(item.layers) == 0 {
					return archiveError("repositories 与 Docker 镜像清单不一致")
				}
				top := item.layers[len(item.layers)-1]
				if top != layer+"/layer.tar" && top != "blobs/sha256/"+layer {
					return archiveError("repositories 的镜像层与清单不一致")
				}
			}
		}
	}
	_, layoutPresent := a.members["oci-layout"]
	_, indexPresent := a.members["index.json"]
	if !layoutPresent && !indexPresent {
		return nil
	}
	var layout oci.ImageLayout
	var idx indexDocument
	if _, err := a.metadata("oci-layout", &layout); err != nil {
		return err
	}
	if _, err := a.metadata("index.json", &idx); err != nil {
		return err
	}
	if layout.Version != "1.0.0" || idx.SchemaVersion != 2 || len(idx.Manifests) > 1024 {
		return archiveError("不支持此 OCI 索引")
	}
	v := indexVerifier{archive: a, blobs: map[string]indexDocument{}, seen: map[string]bool{}}
	found := map[string]bool{}
	for _, desc := range idx.Manifests {
		item, err := v.resolve(desc, 0)
		if err != nil {
			return err
		}
		found[item.image.ImageID] = true
	}
	if len(found) != len(a.configs) || len(v.seen) != len(a.tags) {
		return archiveError("OCI 索引与 Docker 镜像清单不一致")
	}
	return nil
}

func (v *indexVerifier) valid(d oci.Descriptor) bool {
	m, ok := v.archive.members[blobName(d.Digest.String())]
	return ok && m.size == d.Size && immutableID.MatchString(d.Digest.String()) && len(d.Data) == 0 && len(d.URLs) == 0
}

// A Docker save may carry both the classic manifest and an OCI index.
// Require the same image identities, layers and top-level tag assignments
// regardless of which representation a target Engine will load.
func (v *indexVerifier) resolve(d oci.Descriptor, depth int) (*saveImage, error) {
	v.visits++
	if depth > 8 || v.visits > 4096 || !v.valid(d) {
		return nil, archiveError("OCI 描述符过多或内容无效")
	}
	key := d.Digest.String()
	doc, ok := v.blobs[key]
	if !ok {
		got, err := v.archive.metadata(blobName(key), &doc)
		if err != nil || got != key {
			return nil, archiveError("OCI 镜像清单摘要不匹配")
		}
		v.blobs[key] = doc
	}
	if doc.SchemaVersion != 2 || (doc.MediaType != "" && doc.MediaType != d.MediaType) {
		return nil, archiveError("OCI 镜像清单类型不匹配")
	}
	var entry *saveImage
	switch d.MediaType {
	case oci.MediaTypeImageIndex, "application/vnd.docker.distribution.manifest.list.v2+json":
		if len(doc.Manifests) != 1 {
			return nil, archiveError("嵌套索引包含多个平台，请按单一架构重新导出")
		}
		child, err := v.resolve(doc.Manifests[0], depth+1)
		if err != nil {
			return nil, err
		}
		entry = child
	case oci.MediaTypeImageManifest, "application/vnd.docker.distribution.manifest.v2+json":
		entry = v.archive.configs[doc.Config.Digest.String()]
		if !v.valid(doc.Config) || entry == nil || len(doc.Layers) != len(entry.layers) {
			return nil, archiveError("OCI 镜像配置与 Docker 清单不一致")
		}
		for i, layer := range doc.Layers {
			if !v.valid(layer) || blobName(layer.Digest.String()) != entry.layers[i] {
				return nil, archiveError("OCI 镜像层与 Docker 清单不一致")
			}
		}
	default:
		return nil, archiveError("不支持此 OCI 描述符类型")
	}
	variant := entry.image.Variant
	if variant == "" {
		switch entry.image.Architecture {
		case "amd64":
			variant = "v1"
		case "arm64":
			variant = "v8"
		}
	}
	if p := d.Platform; p != nil && (p.OS != entry.image.OS || p.Architecture != entry.image.Architecture || p.Variant != "" && p.Variant != variant) {
		return nil, archiveError("OCI 架构与镜像配置不一致")
	}
	full, ref := d.Annotations["io.containerd.image.name"], d.Annotations[oci.AnnotationRefName]
	if full == "" && ref == "" {
		return entry, nil
	}
	if full == "" {
		full = ref
	}
	tag, err := canonicalTag(full)
	if err != nil || v.archive.tags[tag] != entry {
		return nil, archiveError("OCI 标签与 Docker 清单不一致")
	}
	if ref != "" && ref != full && ref != full[strings.LastIndex(full, ":")+1:] {
		return nil, archiveError("OCI 标签声明不一致")
	}
	if depth == 0 {
		v.seen[tag] = true
	}
	return entry, nil
}
