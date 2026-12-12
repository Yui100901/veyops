package imagearchive

import (
	"strings"

	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

type indexVerifier struct {
	archive  *saveArchive
	blobs    map[string]indexDocument
	seen     map[string]bool
	visits   int
	images   map[string]bool
	subjects []string
}

type indexDocument struct {
	SchemaVersion int              `json:"schemaVersion"`
	MediaType     string           `json:"mediaType"`
	Manifests     []oci.Descriptor `json:"manifests"`
	Subject       *oci.Descriptor  `json:"subject"`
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
	v := indexVerifier{archive: a, blobs: map[string]indexDocument{}, seen: map[string]bool{}, images: map[string]bool{}}
	found := map[string]bool{}
	for _, desc := range idx.Manifests {
		item, err := v.resolve(desc, 0)
		if err != nil {
			return err
		}
		if item != nil {
			found[item.image.ImageID] = true
		}
	}
	for _, digest := range v.subjects {
		if !v.images[digest] {
			return archiveError("OCI 证明文件没有关联到归档中的镜像")
		}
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
		if child == nil {
			return nil, archiveError("OCI 索引不能用证明文件代替镜像")
		}
		entry = child
	case oci.MediaTypeImageManifest, "application/vnd.docker.distribution.manifest.v2+json":
		entry = v.archive.configs[doc.Config.Digest.String()]
		if !v.valid(doc.Config) {
			return nil, archiveError("OCI 配置描述符与文件内容不一致")
		}
		if entry == nil {
			if depth == 0 {
				return nil, v.verifyAttestation(d, doc)
			}
			return nil, archiveError("嵌套 OCI 索引包含未声明的镜像配置")
		}
		if len(doc.Layers) != len(entry.layers) {
			return nil, archiveError("OCI 镜像层数与 Docker 清单不一致")
		}
		for i, layer := range doc.Layers {
			if !v.valid(layer) || blobName(layer.Digest.String()) != entry.layers[i] {
				return nil, archiveError("OCI 镜像层与 Docker 清单不一致")
			}
		}
	default:
		return nil, archiveError("不支持此 OCI 描述符类型")
	}
	v.images[key] = true
	if entry.descriptors == nil {
		entry.descriptors = map[string]bool{}
	}
	entry.descriptors[key] = true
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

// Containerd can export an attestation (e.g. a software bill of materials)
// alongside a single image. It has its own config but is not a loadable tag.
// Require a verified image subject, no names, and only in-toto payloads.
func (v *indexVerifier) verifyAttestation(d oci.Descriptor, doc indexDocument) error {
	bad := archiveError("OCI 索引包含未声明的镜像或无效证明文件")
	a := d.Annotations
	if a["io.containerd.image.name"] != "" || a[oci.AnnotationRefName] != "" || d.MediaType != oci.MediaTypeImageManifest || doc.Config.MediaType != oci.MediaTypeImageConfig || len(doc.Layers) == 0 || len(doc.Layers) > 512 {
		return bad
	}
	if p := d.Platform; p != nil && (p.OS != "unknown" || p.Architecture != "unknown") {
		return bad
	}
	subject := a["io.containerd.manifest.subject"]
	if kind := a["vnd.docker.reference.type"]; kind != "" {
		if kind != "attestation-manifest" || subject != "" && subject != a["vnd.docker.reference.digest"] {
			return bad
		}
		subject = a["vnd.docker.reference.digest"]
	}
	if doc.Subject != nil {
		id := doc.Subject.Digest.String()
		if !v.valid(*doc.Subject) || subject != "" && subject != id {
			return bad
		}
		subject = id
	}
	if !immutableID.MatchString(subject) {
		return bad
	}
	var cfg saveConfig
	key := doc.Config.Digest.String()
	got, err := v.archive.metadata(blobName(key), &cfg)
	if err != nil || got != key || cfg.Architecture != "unknown" || cfg.OS != "unknown" || cfg.RootFS.Type != "layers" || len(cfg.RootFS.DiffIDs) != len(doc.Layers) {
		return bad
	}
	for i, l := range doc.Layers {
		if !v.valid(l) || l.MediaType != "application/vnd.in-toto+json" {
			return bad
		}
		sum, err := v.archive.layer(blobName(l.Digest.String()))
		if err != nil || sum.raw != l.Digest.String() || sum.diff != cfg.RootFS.DiffIDs[i] {
			return bad
		}
	}
	v.subjects = append(v.subjects, subject)
	return nil
}
