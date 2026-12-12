package control

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

type fleetRegistry struct{ address, user, password, pin string }
type fleetRegistries struct{ source, target fleetRegistry }

func (r fleetRegistries) pins() [2]string { return [2]string{r.source.pin, r.target.pin} }
func (r fleetRegistry) host() string {
	if r.address == "localhost" || strings.ContainsAny(r.address, ".:") {
		return r.address
	}
	return r.address + ":443"
}
func (r fleetRegistry) auth() (string, error) {
	return authconfig.Encode(registry.AuthConfig{Username: r.user, Password: r.password, ServerAddress: r.host()})
}
func (p fleetPreview) registries(q *request) (fleetRegistries, error) {
	var pair fleetRegistries
	for i, id := range []string{p.SourceRegistry, p.TargetRegistry} {
		if id == "" {
			continue
		}
		r, err := q.registryRow(id, false)
		if err != nil {
			return pair, err
		}
		address, err := registryapi.Address(field(r, "registry_url"))
		if err != nil {
			return pair, reject(400, "镜像仓库地址无效")
		}
		user, password, err := q.registryLogin(r)
		if err != nil {
			return pair, err
		}
		credential := field(r, "credential_id")
		var nonce string
		if credential != "" {
			if err = q.row("select nonce from credentials where id=? and status='ACTIVE'", credential).Scan(&nonce); err != nil {
				return pair, err
			}
		}
		endpoint := fleetRegistry{address, user, password, selectionHash([]any{id, address, credential, nonce})}
		if i == 0 {
			pair.source = endpoint
		} else {
			pair.target = endpoint
		}
	}
	return pair, nil
}

type fleetTag struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
}
type fleetSync struct {
	Source         fleetTag `json:"source"`
	Dest           fleetTag `json:"dest"`
	Platform       string   `json:"platform"`
	Index          string   `json:"index"`
	Manifest       string   `json:"manifest"`
	Config         string   `json:"config"`
	Engine         string   `json:"engine"`
	SourceAddress  string   `json:"sourceAddress"`
	TargetAddress  string   `json:"targetAddress"`
	Push           bool     `json:"push"`
	Replace        bool     `json:"replace"`
	PreviousLocal  string   `json:"previousLocal,omitempty"`
	PreviousRemote string   `json:"previousRemote,omitempty"`
}

func (v fleetSync) local() string {
	return (fleetRegistry{address: v.TargetAddress}).host() + "/" + v.Dest.Repository + ":" + v.Dest.Tag
}
func (v fleetSync) platform() oci.Platform {
	os, rest, _ := strings.Cut(v.Platform, "/")
	arch, variant, _ := strings.Cut(rest, "/")
	return oci.Platform{OS: os, Architecture: arch, Variant: variant}
}
func (v fleetSync) matches(id string) bool { return id == v.Config || id == v.Manifest }

// Read the top-level bytes to distinguish an index from a single manifest.
// The SDK verifies the selected child and config and checks their platform.
// Refuse ambiguous selections rather than picking the first matching index entry.
func (v *fleetSync) resolve(q *request, src fleetRegistry) error {
	ctx := q.Context()
	r, err := registryapi.Distribution(src.address, src.user, src.password, v.Source.Repository, q.api.RegistryTransport)
	if err != nil {
		return err
	}
	top, body, err := registryapi.ReadManifest(ctx, r, v.Source.Repository, v.Source.Tag)
	if errors.Is(err, registryapi.ErrManifestMissing) {
		return imageConflict("源标签不存在")
	}
	if err != nil {
		return err
	}
	var index oci.Index
	if err = json.Unmarshal(body, &index); err != nil {
		return err
	}
	platform := v.platform()
	v.Index = top
	v.Manifest = top
	if index.Manifests != nil {
		count := 0
		for _, child := range index.Manifests {
			p := child.Platform
			if p != nil && p.OS == platform.OS && p.Architecture == platform.Architecture && (platform.Variant == "" || platform.Variant == p.Variant) {
				count++
				v.Manifest = child.Digest.String()
			}
		}
		if count != 1 || !dockerinventory.ImageID.MatchString(v.Manifest) {
			return imageConflict("所选平台缺失或存在多个候选")
		}
	}
	m, d, err := r.Manifest(ctx, v.Source.Repository, v.Source.Tag, platform)
	if err != nil || d.String() != top || !dockerinventory.ImageID.MatchString(m.Config.Digest.String()) {
		return imageConflict("源标签已变化或无法验证平台和配置摘要")
	}
	v.Config = m.Config.Digest.String()
	return nil
}
func (v fleetSync) remote(q *request, to fleetRegistry) (string, error) {
	r, err := registryapi.Distribution(to.address, to.user, to.password, v.Dest.Repository, q.api.RegistryTransport)
	if err != nil {
		return "", err
	}
	id, err := registryapi.Digest(q.Context(), r, v.Dest.Repository, v.Dest.Tag)
	if errors.Is(err, registryapi.ErrManifestMissing) {
		return "", nil
	}
	return id, err
}

func (v fleetSync) taggable(q *request, c *client.Client, server string, im client.ImageInspectResult) error {
	if v.matches(im.ID) {
		return nil
	}
	if im.ID != "" && !v.Replace {
		return imageConflict("本地标签冲突，请检查并明确允许覆盖")
	}
	if err := q.imageWritable(server, v.local(), im); err != nil {
		return err
	}
	if im.ID == "" {
		return nil
	}
	if err := q.platformImageRefs(v.Engine, im.ID); err != nil {
		return err
	}
	users, err := c.ContainerList(q.Context(), client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("ancestor", im.ID)})
	if err != nil {
		return err
	}
	if len(users.Items) > 0 {
		return imageConflict("目标标签对应镜像有容器使用")
	}
	return nil
}

func (p fleetPreview) previewSync(q *request, c *client.Client, engine, server, ref string, r fleetRegistries) (fleetSync, string, error) {
	repo, tag, _ := strings.Cut(ref, ":")
	v := fleetSync{Source: fleetTag{repo, tag}, Dest: fleetTag{p.destination(repo), tag}, Platform: p.Platform, Engine: engine, SourceAddress: r.source.address, TargetAddress: r.source.address, Replace: p.Replace, Push: p.TargetRegistry != ""}
	if v.Push {
		v.TargetAddress = r.target.address
	}
	if _, err := imageNamed(v.local(), true); err != nil {
		return v, "", err
	}
	platform, err := imageEnginePlatform(q.Context(), c)
	target := v.platform()
	if err != nil || !platform.supports(archivedImage{OS: target.OS, Architecture: target.Architecture, Variant: target.Variant}) {
		return v, "", imageConflict("目标引擎不支持所选平台")
	}
	if err = v.resolve(q, r.source); err != nil {
		return v, "", err
	}
	local, err := inspectOptional(q.Context(), c, v.local())
	if err != nil {
		return v, "", err
	}
	v.PreviousLocal = local.ID
	if err = v.taggable(q, c, server, local); err != nil {
		return v, "", err
	}
	msg := "拉取指定平台并打标"
	if v.Push {
		v.PreviousRemote, err = v.remote(q, r.target)
		if err != nil {
			return v, "", err
		}
		if !v.Replace && v.PreviousRemote != "" && v.PreviousRemote != v.Manifest {
			return v, "", imageConflict("仓库标签冲突，请检查并明确允许覆盖")
		}
		msg += "，推送私库"
	}
	if v.matches(local.ID) && (!v.Push || v.PreviousRemote == v.Manifest) {
		msg = "已存在，执行时复核"
	}
	return v, msg, nil
}

func (v fleetSync) apply(q *request, c *client.Client, r fleetRegistries, server string, guard func(context.Context) error) (string, error) {
	ctx := q.Context()
	sdk := images.Engine{Client: c}
	local, err := inspectOptional(ctx, c, v.local())
	if err != nil {
		return "", err
	}
	if !v.matches(local.ID) {
		if local.ID != v.PreviousLocal {
			return "", imageConflict("目标标签在预检后发生变化")
		}
		auth, err := r.source.auth()
		if err != nil {
			return "", err
		}
		source := r.source.host() + "/" + v.Source.Repository + "@" + v.Manifest
		if err = guard(ctx); err != nil {
			return "", err
		}
		_, pullErr := sdk.Pull(ctx, source, auth, nil, v.platform())
		if rejectedImageStream(pullErr, "pull") {
			return "", imageConflict("引擎拒绝拉取指定摘要")
		}
		im, err := c.ImageInspect(ctx, source)
		if err != nil || !v.matches(im.ID) {
			return "", uncertainImage("拉取后未核实指定镜像，请复查")
		}
		local, err = inspectOptional(ctx, c, v.local())
		if err != nil || local.ID != v.PreviousLocal {
			return "", imageConflict("打标前目标标签发生变化")
		}
		if err = v.taggable(q, c, server, local); err != nil {
			return "", err
		}
		if err = guard(ctx); err != nil {
			return "", err
		}
		_, tagErr := c.ImageTag(ctx, client.ImageTagOptions{Source: im.ID, Target: v.local()})
		local, err = c.ImageInspect(ctx, v.local())
		if err != nil || local.ID != im.ID {
			if tagErr != nil {
				return "", uncertainImage("打标回执不完整，请核对目标标签")
			}
			return "", uncertainImage("目标标签核对失败")
		}
	}
	if !v.Push {
		return v.Manifest, nil
	}
	remote, err := v.remote(q, r.target)
	if err != nil {
		return "", err
	}
	if remote == v.Manifest {
		return remote, nil
	}
	if remote != v.PreviousRemote {
		return "", imageConflict("推送前仓库标签已变化")
	}
	auth, err := r.target.auth()
	if err != nil {
		return "", err
	}
	if err = guard(ctx); err != nil {
		return "", err
	}
	current, err := c.ImageInspect(ctx, v.local())
	if err != nil || current.ID != local.ID {
		return "", imageConflict("推送前本地标签已变化")
	}
	receipt, pushErr := sdk.Push(ctx, v.local(), auth, nil)
	if rejectedImageStream(pushErr, "push") {
		return "", imageConflict("引擎拒绝推送镜像")
	}
	remote, err = v.remote(q, r.target)
	current, localErr := c.ImageInspect(ctx, v.local())
	if err != nil || localErr != nil || current.ID != local.ID || remote == "" || remote != v.Manifest && (receipt.ManifestDigest == "" || remote != receipt.ManifestDigest.String()) {
		return "", uncertainImage("请核对私库标签与推送摘要")
	}
	if remote != v.Manifest {
		// Some engines serialize manifests differently on push. Verify the
		// destination config for the requested platform before accepting it.
		check := fleetSync{Source: v.Dest, Platform: v.Platform}
		if err := check.resolve(q, r.target); err != nil || check.Index != remote || check.Config != v.Config {
			return "", uncertainImage("私库返回的镜像配置与来源不一致")
		}
	}
	return remote, nil
}
