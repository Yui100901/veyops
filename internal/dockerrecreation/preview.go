package dockerrecreation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

var Immutable = regexp.MustCompile("^(?:[a-z0-9][a-z0-9._:/-]*@)?sha256:[a-f0-9]{64}$")
var fullID = regexp.MustCompile("^[a-f0-9]{64}$")

type mountView struct {
	Type     string  `json:"type"`
	Name     *string `json:"name"`
	Target   string  `json:"target"`
	Writable bool    `json:"writable"`
}
type Preview struct {
	Summary
	Runtime     string      `json:"-"`
	TagWarning  string      `json:"tagWarning,omitempty"`
	Reference   string      `json:"reference"`
	Mounts      []mountView `json:"mounts"`
	Networks    []string    `json:"networks"`
	Ports       []string    `json:"ports"`
	Healthcheck bool        `json:"healthcheck"`
}
type prepared struct {
	preview     Preview
	source      container.InspectResponse
	fingerprint string
}

func (d *Moby) Prepare(ctx context.Context, id, ref, endpoint string) (Preview, string, error) {
	p, e := d.prepare(ctx, id, ref, endpoint)
	return p.preview, p.fingerprint, e
}

func (d *Moby) prepare(ctx context.Context, id, ref, endpoint string) (prepared, error) {
	var plan prepared
	if !fullID.MatchString(id) || (ref != "" && (!Immutable.MatchString(ref) || len(ref) > 512)) {
		return plan, conflict("需要完整容器 ID 和不可变镜像引用")
	}
	engine, e := d.DaemonID(ctx)
	if e != nil {
		return plan, e
	}
	c, e := d.InspectContext(ctx, id)
	if e != nil {
		return plan, e
	}
	if engine == "" || c.ID != id || c.Config == nil || c.HostConfig == nil || c.State == nil || c.NetworkSettings == nil {
		return plan, conflict("原容器身份或配置不完整")
	}
	name := strings.TrimPrefix(c.Name, "/")
	cfg, h := c.Config, c.HostConfig
	if name == "" || strings.HasPrefix(name, "veyops-previous-") || strings.HasPrefix(name, "veyops-next-") || cfg.Labels["com.docker.compose.project"] != "" || cfg.Labels["com.docker.swarm.service.id"] != "" {
		return plan, conflict("请选择独立容器，保留实例、Compose 和 Swarm 容器请从对应入口管理")
	}
	if c.State.Status != container.StateRunning && c.State.Status != container.StateExited && c.State.Status != container.StateCreated {
		return plan, conflict("仅支持运行中或已停止的容器")
	}
	if h.AutoRemove || h.ContainerIDFile != "" || len(h.VolumesFrom) > 0 || len(h.Links) > 0 || h.PublishAllPorts {
		return plan, conflict("自动清理、固定 ID 文件、继承卷、容器链接或动态端口需要人工迁移")
	}
	if c.State.Running && cfg.StopTimeout != nil && (*cfg.StopTimeout < 0 || *cfg.StopTimeout > 90) {
		return plan, conflict("停止超出恢复窗口，请先停止容器")
	}
	for _, mode := range []string{string(h.NetworkMode), string(h.PidMode), string(h.IpcMode)} {
		if strings.HasPrefix(mode, "container:") {
			return plan, conflict("共享命名空间的容器不能独立重建")
		}
	}
	if ref == "" {
		ref = c.Image
	}
	if !Immutable.MatchString(ref) {
		return plan, conflict("原镜像 ID 无效")
	}
	image, e := d.client.ImageInspect(ctx, ref)
	if e != nil {
		return plan, conflict("原镜像或目标镜像在本机不可读，请按镜像 ID 或摘要恢复镜像并重新预览")
	}
	if image.Os != "linux" || !strings.HasPrefix(image.ID, "sha256:") || !fullID.MatchString(strings.TrimPrefix(image.ID, "sha256:")) || (strings.HasPrefix(ref, "sha256:") && ref != image.ID) {
		return plan, conflict("请选择可核验的本机 Linux 镜像")
	}
	policy := h.RestartPolicy
	if policy.Name == "" {
		policy.Name = container.RestartPolicyDisabled
	}
	p := Preview{Summary: Summary{engine, id, c.Image, image.ID, name, c.State.Running, policy}, Reference: ref, Networks: []string{}, Ports: []string{}, Mounts: []mountView{}, Healthcheck: cfg.Healthcheck != nil && len(cfg.Healthcheck.Test) > 0 && cfg.Healthcheck.Test[0] != "NONE"}
	p.Runtime = cfg.Labels["io.veyops.service"]
	// The mutable name is informational only. Never select it as the image.
	if ref == c.Image && cfg.Image != "" && !Immutable.MatchString(cfg.Image) {
		if _, err := reference.ParseNormalizedNamed(cfg.Image); err == nil {
			tagged, err := d.client.ImageInspect(ctx, cfg.Image)
			if err != nil || tagged.ID != c.Image {
				p.TagWarning = "原镜像标签已变更或不可用。仅使用下方原镜像 ID，不拉取或切换标签。"
			}
		}
	}
	for port, bindings := range h.PortBindings {
		if len(bindings) == 0 {
			return plan, conflict("动态端口不能保证原映射")
		}
		for _, b := range bindings {
			if b.HostPort == "" || b.HostPort == "0" {
				return plan, conflict("动态端口不能保证原映射")
			}
			ip := "*"
			if b.HostIP.IsValid() {
				ip = b.HostIP.String()
			}
			p.Ports = append(p.Ports, ip+":"+b.HostPort+" → "+port.String())
		}
	}
	slices.Sort(p.Ports)
	sort.Slice(c.Mounts, func(i, j int) bool { return c.Mounts[i].Destination < c.Mounts[j].Destination })
	volumes := map[string]any{}
	mounted := map[string]bool{}
	for _, m := range c.Mounts {
		mounted[m.Destination] = true
		var volume *string
		switch m.Type {
		case mount.TypeVolume:
			v, e := d.client.VolumeInspect(ctx, m.Name, client.VolumeInspectOptions{})
			if e != nil {
				return plan, e
			}
			if m.Name == "" || v.Volume.Name != m.Name {
				return plan, conflict("挂载卷身份不明确")
			}
			volume = &m.Name
			volumes[m.Name] = []any{v.Volume.Driver, v.Volume.CreatedAt, v.Volume.Options, v.Volume.Scope}
		case mount.TypeBind, mount.TypeTmpfs:
		default:
			return plan, conflict("存在无法安全复用的挂载类型")
		}
		p.Mounts = append(p.Mounts, mountView{string(m.Type), volume, m.Destination, m.RW})
	}
	sort.Slice(p.Mounts, func(i, j int) bool { return p.Mounts[i].Target < p.Mounts[j].Target })
	if image.Config != nil {
		for v := range image.Config.Volumes {
			if !mounted[v] {
				return plan, conflict("目标镜像声明了源容器没有的卷")
			}
		}
	}
	netIDs := map[string]string{}
	for n, ep := range c.NetworkSettings.Networks {
		if ep == nil || len(ep.Links) > 0 || (ep.IPAMConfig != nil && (ep.IPAMConfig.IPv4Address.IsValid() || ep.IPAMConfig.IPv6Address.IsValid() || len(ep.IPAMConfig.LinkLocalIPs) > 0)) {
			return plan, conflict("固定网络地址或容器链接无法安全并存")
		}
		sel := ep.NetworkID
		if sel == "" {
			sel = n
		}
		net, e := d.client.NetworkInspect(ctx, sel, client.NetworkInspectOptions{})
		if e != nil {
			return plan, e
		}
		if net.Network.ID == "" || net.Network.Name != n || (ep.NetworkID != "" && ep.NetworkID != net.Network.ID) {
			return plan, conflict("网络身份已变化")
		}
		netIDs[n] = net.Network.ID
		p.Networks = append(p.Networks, n)
	}
	slices.Sort(p.Networks)
	peers, e := d.client.ContainerList(ctx, client.ContainerListOptions{All: true})
	if e != nil {
		return plan, e
	}
	for _, peer := range peers.Items {
		if peer.ID != id && (peer.HostConfig.NetworkMode == "container:"+id || peer.HostConfig.NetworkMode == "container:"+name) {
			return plan, conflict("其他实例正在共享源容器的网络命名空间")
		}
	}
	key, e := json.Marshal([]any{endpoint, engine, id, c.Name, c.Image, cfg, h, c.State.Status, c.State.StartedAt, c.State.FinishedAt, c.RestartCount, c.Mounts, volumes, c.NetworkSettings, netIDs, image.ID})
	if e != nil {
		return plan, e
	}
	return prepared{p, c, fmt.Sprintf("go1:%x", sha256.Sum256(key))}, nil
}
