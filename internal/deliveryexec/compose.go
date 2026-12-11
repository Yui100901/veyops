package deliveryexec

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	moby "github.com/moby/moby/client"
)

const projectLabel = "com.docker.compose.project"
const serviceLabel = "com.docker.compose.service"
const managedLabel = "io.veyops.compose.managed"
const hashLabel = "io.veyops.compose.config-hash"
const opLabel = "io.veyops.compose.operation"

var imageDigest = regexp.MustCompile("^sha256:[0-9a-f]{64}$")

type Resource struct {
	Key, Name, Driver string
	External          bool
}
type Service struct {
	Name, Image string
	Spec        json.RawMessage
	Depends     map[string]string
}
type Plan struct {
	Project           string
	Services          []Service
	Networks, Volumes []Resource
}
type Binding struct {
	Plan     Plan
	Pins     map[string]string
	EngineID string
}
type Switch struct {
	service                  Service
	name, next, backup, id   string
	old                      *container.InspectResponse
	touched, created, reused bool
}
type Connect func(context.Context, func(*moby.Client) error) error
type Uncertain struct{ Reason string }

func (u Uncertain) Error() string { return u.Reason }
func daemon(ctx context.Context, c *moby.Client, id string) error {
	info, e := c.Info(ctx, moby.InfoOptions{})
	if e != nil {
		return e
	}
	if id == "" || info.Info.ID != id {
		return errors.New("发布目标 Docker 引擎已变化")
	}
	return nil
}
func lookup(ctx context.Context, c *moby.Client, id string) (*container.InspectResponse, error) {
	r, e := c.ContainerInspect(ctx, id, moby.ContainerInspectOptions{})
	if errdefs.IsNotFound(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	if r.Container.Config == nil || r.Container.State == nil || r.Container.ID == "" {
		return nil, errors.New("容器现场信息不完整")
	}
	return &r.Container, nil
}
func resources(ctx context.Context, c *moby.Client, p Plan) error {
	type missing struct {
		kind     string
		resource Resource
		labels   map[string]string
	}
	var pending []missing
	inspect := func(r missing) error {
		var labels map[string]string
		var name, driver string
		if r.kind == "network" {
			x, e := c.NetworkInspect(ctx, r.resource.Name, moby.NetworkInspectOptions{})
			if e != nil {
				return e
			}
			labels, name, driver = x.Network.Labels, x.Network.Name, x.Network.Driver
		} else {
			x, e := c.VolumeInspect(ctx, r.resource.Name, moby.VolumeInspectOptions{})
			if e != nil {
				return e
			}
			labels, name, driver = x.Volume.Labels, x.Volume.Name, x.Volume.Driver
		}
		if name != r.resource.Name || r.resource.Driver != "" && driver != r.resource.Driver {
			return errors.New("Compose 资源配置已变化")
		}
		if !r.resource.External {
			for k, v := range r.labels {
				if labels[k] != v {
					return errors.New("Compose 资源归属冲突")
				}
			}
		}
		return nil
	}
	for _, group := range []struct {
		kind string
		rows []Resource
	}{{"volume", p.Volumes}, {"network", p.Networks}} {
		for _, item := range group.rows {
			r := missing{group.kind, item, map[string]string{projectLabel: p.Project, "com.docker.compose." + group.kind: item.Key, managedLabel: "1"}}
			err := inspect(r)
			if err == nil {
				continue
			}
			if !errdefs.IsNotFound(err) || item.External {
				return err
			}
			pending = append(pending, r)
		}
	}
	for _, r := range pending {
		var e error
		if r.kind == "network" {
			_, e = c.NetworkCreate(ctx, r.resource.Name, moby.NetworkCreateOptions{Driver: r.resource.Driver, Labels: r.labels})
		} else {
			_, e = c.VolumeCreate(ctx, moby.VolumeCreateOptions{Name: r.resource.Name, Driver: r.resource.Driver, Labels: r.labels})
		}
		if e != nil {
			return e
		}
		if e = inspect(r); e != nil {
			return e
		}
	}
	return nil
}
func options(s Service, old *container.InspectResponse) (moby.ContainerCreateOptions, error) {
	var config container.Config
	var extra struct {
		HostConfig       *container.HostConfig
		NetworkingConfig *network.NetworkingConfig
	}
	if e := json.Unmarshal(s.Spec, &config); e != nil {
		return moby.ContainerCreateOptions{}, e
	}
	if e := json.Unmarshal(s.Spec, &extra); e != nil {
		return moby.ContainerCreateOptions{}, e
	}
	h := extra.HostConfig
	if h == nil || extra.NetworkingConfig == nil || config.Labels == nil {
		return moby.ContainerCreateOptions{}, errors.New("缺少 Compose 容器配置")
	}
	if old != nil {
		explicit := map[string]bool{}
		if old.HostConfig != nil {
			for _, m := range old.HostConfig.Mounts {
				explicit[m.Target] = true
			}
		}
		for _, m := range old.Mounts {
			if m.Type != mount.TypeVolume || m.Name == "" {
				continue
			}
			found := false
			for i := range h.Mounts {
				v := &h.Mounts[i]
				if v.Target != m.Destination {
					continue
				}
				found = true
				if v.Type == mount.TypeVolume && v.Source == "" {
					v.Source = m.Name
					v.VolumeOptions = &mount.VolumeOptions{NoCopy: true}
				}
			}
			if _, ok := old.Config.Volumes[m.Destination]; ok && !found && !explicit[m.Destination] {
				h.Mounts = append(h.Mounts, mount.Mount{Type: mount.TypeVolume, Source: m.Name, Target: m.Destination, ReadOnly: !m.RW, VolumeOptions: &mount.VolumeOptions{NoCopy: true}})
			}
		}
	}
	config.Image = s.Image
	return moby.ContainerCreateOptions{Config: &config, HostConfig: h, NetworkingConfig: extra.NetworkingConfig}, nil
}

func wait(ctx context.Context, c *moby.Client, id, condition string) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	for {
		r, e := lookup(ctx, c, id)
		if e != nil {
			return e
		}
		if r == nil {
			return errors.New("候选容器已移除")
		}
		s := r.State
		exited := s.Status == "exited" && s.ExitCode == 0
		switch condition {
		case "service_started":
			if s.Status == "running" || exited {
				return nil
			}
		case "service_healthy":
			if s.Status == "running" && s.Health != nil && s.Health.Status == "healthy" {
				return nil
			}
		case "service_completed_successfully":
			if exited {
				return nil
			}
		default:
			return errors.New("无效的 Compose 依赖条件")
		}
		if s.Status == "exited" || s.Status == "dead" || s.Status == "removing" || s.Health != nil && s.Health.Status == "unhealthy" || condition == "service_healthy" && s.Health == nil {
			return errors.New("容器未满足依赖或健康条件")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
}
func rename(ctx context.Context, c *moby.Client, id, name string) error {
	_, e := c.ContainerRename(ctx, id, moby.ContainerRenameOptions{NewName: name})
	return e
}
func start(ctx context.Context, c *moby.Client, id string) error {
	_, e := c.ContainerStart(ctx, id, moby.ContainerStartOptions{})
	return e
}
func stop(ctx context.Context, c *moby.Client, id string) error {
	_, e := c.ContainerStop(ctx, id, moby.ContainerStopOptions{})
	return e
}
func remove(ctx context.Context, c *moby.Client, id string) error {
	_, e := c.ContainerRemove(ctx, id, moby.ContainerRemoveOptions{})
	return e
}

func Apply(ctx context.Context, b Binding, connect Connect) error {
	token := uuid.NewString()
	steps := make([]*Switch, 0, len(b.Plan.Services))
	byName := map[string]*Switch{}
	e := connect(ctx, func(c *moby.Client) error {
		if err := daemon(ctx, c, b.EngineID); err != nil {
			return err
		}
		if b.Plan.Project == "" || len(b.Plan.Services) == 0 {
			return errors.New("缺少 Compose 项目或服务")
		}
		for i, s := range b.Plan.Services {
			if byName[s.Name] != nil || s.Name == "" || !imageDigest.MatchString(b.Pins[s.Image]) {
				return errors.New("服务或镜像固定引用无效")
			}
			for dep := range s.Depends {
				if byName[dep] == nil {
					return errors.New("Compose 依赖顺序无效")
				}
			}
			im, err := c.ImageInspect(ctx, s.Image)
			if err != nil {
				return err
			}
			if im.ID != b.Pins[s.Image] {
				return errors.New("镜像标签与已确认 ID 不符")
			}
			name := b.Plan.Project + "-" + s.Name + "-1"
			old, err := lookup(ctx, c, name)
			if err != nil {
				return err
			}
			if old != nil && (old.Config.Labels[managedLabel] != "1" || old.Config.Labels[projectLabel] != b.Plan.Project || old.Config.Labels[serviceLabel] != s.Name || old.Name != "/"+name) {
				return errors.New("服务名称被其他容器占用")
			}
			step := &Switch{service: s, name: name, next: fmt.Sprintf("veyops-candidate-%s-%d", token, i), backup: fmt.Sprintf("veyops-retained-%s-%d", token, i), old: old}
			steps = append(steps, step)
			byName[s.Name] = step
		}
		members, err := c.ContainerList(ctx, moby.ContainerListOptions{All: true, Filters: moby.Filters{}.Add("label", projectLabel+"="+b.Plan.Project)})
		if err != nil {
			return err
		}
		for _, m := range members.Items {
			v := byName[m.Labels[serviceLabel]]
			if v == nil || v.old == nil || v.old.ID != m.ID {
				return errors.New("项目含未知实例或待恢复的副本")
			}
		}
		if err = resources(ctx, c, b.Plan); err != nil {
			return err
		}
		for _, s := range steps {
			spec, err := options(s.service, s.old)
			if err != nil {
				return err
			}
			if spec.Config.Labels[projectLabel] != b.Plan.Project || spec.Config.Labels[serviceLabel] != s.service.Name || spec.Config.Labels[managedLabel] != "1" {
				return errors.New("Compose 标签与计划不符")
			}
			if len(spec.NetworkingConfig.EndpointsConfig) > 1 && apiBelow144(c.ClientVersion()) {
				return errors.New("多网络部署需要 Engine API 1.44")
			}
			image, _ := json.Marshal(s.service.Image)
			pin, _ := json.Marshal(b.Pins[s.service.Image])
			hash := fmt.Sprintf("%x", sha256.Sum256([]byte("["+string(image)+","+string(s.service.Spec)+","+string(pin)+"]")))
			if s.old != nil && s.old.Config.Labels[hashLabel] == hash && s.old.Image == b.Pins[s.service.Image] {
				s.reused = true
				s.id = s.old.ID
				continue
			}
			spec.Name = s.next
			spec.Config.Labels[hashLabel] = hash
			spec.Config.Labels[opLabel] = token
			s.created = true
			candidate, err := c.ContainerCreate(ctx, spec)
			if err != nil {
				return err
			}
			s.id = candidate.ID
			actual, err := lookup(ctx, c, s.id)
			if err != nil {
				return err
			}
			if actual == nil || actual.Image != b.Pins[s.service.Image] {
				return errors.New("创建期间镜像标签变化")
			}
		}
		for _, s := range steps {
			for dep, condition := range s.service.Depends {
				if err := wait(ctx, c, byName[dep].id, condition); err != nil {
					return err
				}
			}
			if !s.reused {
				if s.old != nil {
					active, err := lookup(ctx, c, s.name)
					if err != nil {
						return err
					}
					if active == nil || active.ID != s.old.ID {
						return errors.New("旧实例已变化")
					}
					s.touched = true
					if s.old.State.Running {
						if err = stop(ctx, c, s.old.ID); err != nil {
							return err
						}
					}
					if err = rename(ctx, c, s.old.ID, s.backup); err != nil {
						return err
					}
				}
				if err := rename(ctx, c, s.id, s.name); err != nil {
					return err
				}
			}
			if !s.reused || !s.old.State.Running {
				s.touched = true
				if err := start(ctx, c, s.id); err != nil {
					return err
				}
			}
			now, err := lookup(ctx, c, s.id)
			if err != nil {
				return err
			}
			if now == nil || now.Name != "/"+s.name || now.Image != b.Pins[s.service.Image] {
				return errors.New("候选服务身份已变化")
			}
			cond := "service_started"
			if now.State.Health != nil {
				cond = "service_healthy"
			}
			if err = wait(ctx, c, s.id, cond); err != nil {
				return err
			}
		}
		return nil
	})
	changed := slices.ContainsFunc(steps, func(s *Switch) bool { return s.created || s.touched })
	if !changed {
		return e
	}
	recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 120*time.Second)
	defer cancel()
	if e != nil {
		r := connect(recoverCtx, func(c *moby.Client) error {
			if err := daemon(recoverCtx, c, b.EngineID); err != nil {
				return err
			}
			return restore(recoverCtx, c, steps, token)
		})
		if r != nil {
			return Uncertain{"Compose 激活失败，恢复结果待核对"}
		}
		return errors.New("Compose 激活失败，本次容器变更已撤销")
	}
	if !slices.ContainsFunc(steps, func(s *Switch) bool { return s.old != nil && !s.reused }) {
		return nil
	}
	r := connect(recoverCtx, func(c *moby.Client) error {
		if err := daemon(recoverCtx, c, b.EngineID); err != nil {
			return err
		}
		for _, s := range steps {
			if s.old == nil || s.reused {
				continue
			}
			old, err := lookup(recoverCtx, c, s.old.ID)
			if err != nil {
				return err
			}
			if old == nil || old.Name != "/"+s.backup {
				return errors.New("旧副本身份变化")
			}
			if err = remove(recoverCtx, c, old.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if r != nil {
		return Uncertain{"发布已切换，旧实例清理待核对"}
	}
	return nil
}

func apiBelow144(version string) bool {
	var major, minor int
	_, err := fmt.Sscanf(strings.TrimPrefix(version, "v"), "%d.%d", &major, &minor)
	return err != nil || major < 1 || major == 1 && minor < 44
}

func restore(ctx context.Context, c *moby.Client, steps []*Switch, token string) error {
	var failures []error
	for i := len(steps) - 1; i >= 0; i-- {
		s := steps[i]
		err := func() error {
			if s.created {
				ref := s.id
				if ref == "" {
					ref = s.next
				}
				candidate, e := lookup(ctx, c, ref)
				if e != nil {
					return e
				}
				if candidate != nil {
					if candidate.Config.Labels[opLabel] != token {
						return errors.New("候选实例归属变化")
					}
					if candidate.State.Running {
						if e = stop(ctx, c, candidate.ID); e != nil {
							return e
						}
					}
					if e = remove(ctx, c, candidate.ID); e != nil {
						return e
					}
				}
			}
			if s.touched && s.old != nil {
				old, e := lookup(ctx, c, s.old.ID)
				if e != nil {
					return e
				}
				if old == nil {
					return errors.New("旧实例不存在")
				}
				if old.Name == "/"+s.backup {
					return rename(ctx, c, old.ID, s.name)
				}
				if old.Name != "/"+s.name {
					return errors.New("旧实例名称变化")
				}
			}
			return nil
		}()
		if err != nil {
			failures = append(failures, err)
		}
	}
	for _, s := range steps {
		if !s.touched || s.old == nil {
			continue
		}
		old, e := lookup(ctx, c, s.old.ID)
		if e == nil && (old == nil || old.Name != "/"+s.name || old.Image != s.old.Image) {
			e = errors.New("旧实例身份变化")
		}
		if e == nil && old.State.Running != s.old.State.Running {
			if s.old.State.Running {
				e = start(ctx, c, old.ID)
			} else {
				e = stop(ctx, c, old.ID)
			}
		}
		if e == nil && s.old.State.Running && s.old.State.Health != nil && s.old.State.Health.Status == "healthy" {
			e = wait(ctx, c, old.ID, "service_healthy")
		}
		if e == nil {
			old, e = lookup(ctx, c, s.old.ID)
			if e == nil && (old == nil || old.State.Running != s.old.State.Running) {
				e = errors.New("旧实例运行状态未恢复")
			}
		}
		if e != nil {
			failures = append(failures, e)
		}
	}
	return errors.Join(failures...)
}
