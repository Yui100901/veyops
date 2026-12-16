package dockerrecreation

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
)

type Journal func(step, candidate string, cutover bool) error

func candidateSource(c container.InspectResponse, id, image string) container.InspectResponse {
	cfg := *c.Config
	cfg.Labels = maps.Clone(cfg.Labels)
	if cfg.Labels == nil {
		cfg.Labels = map[string]string{}
	}
	cfg.Labels["io.veyops.recreation"] = id
	if cfg.Hostname == c.ID[:12] {
		cfg.Hostname = ""
	}
	cfg.Image = image
	c.Image = image
	c.Config = &cfg
	h := *c.HostConfig
	h.Binds = slices.Clone(h.Binds)
	h.Mounts = slices.Clone(h.Mounts)
	for _, m := range c.Mounts {
		if m.Type != mount.TypeVolume {
			continue
		}
		handled := false
		for i := range h.Mounts {
			point := &h.Mounts[i]
			if point.Type == mount.TypeVolume && point.Target == m.Destination {
				opt := mount.VolumeOptions{}
				if point.VolumeOptions != nil {
					opt = *point.VolumeOptions
				}
				opt.NoCopy = true
				point.VolumeOptions = &opt
				if point.Source == "" {
					point.Source = m.Name
				}
				handled = true
				break
			}
		}
		if handled {
			continue
		}
		for i, b := range h.Binds {
			binding := m.Name + ":" + m.Destination
			if b == m.Destination || strings.HasPrefix(b, m.Destination+":") {
				b = m.Name + ":" + b
			}
			if b == binding || strings.HasPrefix(b, binding+":") {
				opts := strings.TrimPrefix(strings.TrimPrefix(b, binding), ":")
				flags := []string{}
				if opts != "" {
					flags = strings.Split(opts, ",")
				}
				if !slices.Contains(flags, "nocopy") {
					flags = append(flags, "nocopy")
				}
				h.Binds[i] = binding + ":" + strings.Join(flags, ",")
				handled = true
				break
			}
		}
		if !handled {
			h.Mounts = append(h.Mounts, mount.Mount{Type: mount.TypeVolume, Source: m.Name, Target: m.Destination, ReadOnly: !m.RW, VolumeOptions: &mount.VolumeOptions{NoCopy: true}})
		}
	}
	c.HostConfig = &h
	for _, ep := range c.NetworkSettings.Networks {
		ep.Aliases = slices.DeleteFunc(slices.Clone(ep.Aliases), func(alias string) bool { return alias == c.ID || alias == c.ID[:12] })
	}
	return c
}
func (d *Moby) Replace(ctx context.Context, p Preview, id, endpoint, fingerprint string, save Journal) (string, error) {
	verify := func() (prepared, error) {
		plan, e := d.prepare(ctx, p.OriginalID, p.Reference, endpoint)
		if e == nil && plan.fingerprint != fingerprint {
			e = conflict("原容器、卷、网络、镜像或连接身份与预览不符")
		}
		return plan, e
	}
	plan, e := verify()
	if e != nil {
		return "", e
	}
	for _, name := range []string{prior(id), staged(id)} {
		existing, e := inspect(ctx, d, name)
		if e != nil {
			return "", e
		}
		if existing != nil {
			return "", conflict("临时名称已被占用")
		}
	}
	candidate := ""
	switched := false
	intent := func(step string) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		daemon, e := d.DaemonID(ctx)
		if e != nil {
			return e
		}
		if daemon != p.EngineID {
			return conflict("Docker 引擎身份已变化")
		}
		return save(step, candidate, switched)
	}
	if e = intent("CREATING"); e != nil {
		return "", e
	}
	candidate, e = d.CreateFromInspectContext(ctx, candidateSource(plan.source, id, p.TargetImage), staged(id))
	if e != nil {
		if errdefs.IsInvalidArgument(e) || errdefs.IsConflict(e) || errdefs.IsNotFound(e) {
			if se := intent("REJECTED"); se != nil {
				return "", se
			}
		}
		return "", e
	}
	if !fullID.MatchString(candidate) {
		return "", conflict("引擎未返回完整候选 ID")
	}
	if e = intent("CANDIDATE"); e != nil {
		return "", e
	}
	if _, e = verify(); e != nil {
		return "", e
	}
	r := Receipt{id, candidate, false, p.Summary}
	checkCandidate := func(name string) (*container.InspectResponse, error) {
		c, e := inspect(ctx, d, candidate)
		if e != nil {
			return nil, e
		}
		if !owned(c, r) || c.Name != "/"+name {
			return nil, conflict("候选容器身份或名称已变化")
		}
		return c, nil
	}
	if _, e = checkCandidate(staged(id)); e != nil {
		return "", e
	}
	switched = true
	if p.WasRunning {
		if e = intent("STOPPING"); e != nil {
			return "", e
		}
		if e = d.StopContext(ctx, p.OriginalID); e != nil {
			return "", e
		}
	}
	old, e := inspect(ctx, d, p.OriginalID)
	if e != nil {
		return "", e
	}
	if old == nil || old.Name != "/"+p.Name || old.Image != p.OriginalImage || old.State.Running {
		return "", conflict("旧容器未停止或已被替换")
	}
	if p.RestartPolicy.Name != container.RestartPolicyDisabled {
		if e = intent("DISABLING_RESTART"); e != nil {
			return "", e
		}
		if e = d.SetRestartPolicy(ctx, p.OriginalID, container.RestartPolicy{Name: container.RestartPolicyDisabled}); e != nil {
			return "", e
		}
	}
	if e = intent("RENAMING_ORIGINAL"); e != nil {
		return "", e
	}
	if e = d.RenameContext(ctx, p.OriginalID, prior(id)); e != nil {
		return "", e
	}
	if _, e = checkCandidate(staged(id)); e != nil {
		return "", e
	}
	if e = intent("RENAMING_CANDIDATE"); e != nil {
		return "", e
	}
	if e = d.RenameContext(ctx, candidate, p.Name); e != nil {
		return "", e
	}
	if p.WasRunning {
		if e = intent("STARTING"); e != nil {
			return "", e
		}
		if e = d.StartContext(ctx, candidate); e != nil {
			return "", e
		}
	}
	if e = intent("VERIFYING"); e != nil {
		return "", e
	}
	timeout, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	actual, e := checkCandidate(p.Name)
	if e != nil {
		return "", e
	}
	health := actual.Config.Healthcheck
	requireHealthy := health != nil && len(health.Test) > 0 && health.Test[0] != "NONE"
	if p.WasRunning {
		if e = d.WaitReadyContext(timeout, candidate, requireHealthy); e != nil {
			return "", conflict("候选启动或健康检查未通过")
		}
	}
	for sample := 0; ; sample++ {
		c, e := checkCandidate(p.Name)
		if e != nil {
			return "", e
		}
		if c.State.Running != p.WasRunning || c.RestartCount != 0 || (p.WasRunning && c.State.Status != container.StateRunning) || (!p.WasRunning && c.State.Status != container.StateCreated && c.State.Status != container.StateExited) {
			return "", conflict("候选未处于预期的稳定状态")
		}
		if c.Config.Labels["io.veyops.service"] != plan.source.Config.Labels["io.veyops.service"] ||
			c.HostConfig.RestartPolicy != plan.source.HostConfig.RestartPolicy ||
			!maps.EqualFunc(c.HostConfig.PortBindings, plan.source.HostConfig.PortBindings, slices.Equal[[]network.PortBinding]) {
			return "", conflict("候选服务标识、重启策略或端口映射与原配置不符")
		}
		if len(c.Mounts) != len(plan.source.Mounts) || c.NetworkSettings == nil || len(c.NetworkSettings.Networks) != len(plan.source.NetworkSettings.Networks) {
			return "", conflict("候选挂载或网络不匹配")
		}
		for _, expected := range plan.source.Mounts {
			if !slices.ContainsFunc(c.Mounts, func(m container.MountPoint) bool {
				return m.Type == expected.Type && m.Destination == expected.Destination && m.Name == expected.Name && m.RW == expected.RW && (m.Type != mount.TypeBind || m.Source == expected.Source)
			}) {
				return "", conflict("候选挂载身份或权限不符")
			}
		}
		for n, expected := range plan.source.NetworkSettings.Networks {
			got := c.NetworkSettings.Networks[n]
			if got == nil || (expected.NetworkID != "" && got.NetworkID != expected.NetworkID && (p.WasRunning || got.NetworkID != "")) {
				return "", conflict("候选网络身份已变化")
			}
		}
		if !p.WasRunning || requireHealthy || sample == 2 {
			break
		}
		select {
		case <-time.After(time.Second):
		case <-timeout.Done():
			return "", timeout.Err()
		}
	}
	old, e = inspect(ctx, d, p.OriginalID)
	if e != nil {
		return "", e
	}
	if old == nil || old.Name != "/"+prior(id) || old.State.Running {
		return "", conflict("旧实例保留状态未确认")
	}
	if e = identity(ctx, d, r); e != nil {
		return "", e
	}
	if !p.WasRunning {
		return "STOPPED", nil
	}
	if requireHealthy {
		return "HEALTHY", nil
	}
	return "RUNNING", nil
}
