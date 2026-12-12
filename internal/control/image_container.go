package control

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

type createImageContainer struct {
	Name, Env string
	Start     bool
	Bindings  network.PortMap
	Mounts    []mount.Mount
}

var newContainerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

var imageVolumeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,511}$`)

func (q *request) newImageContainer(ctx context.Context, c *client.Client, m imageAction, job, server string, evidence map[string]string, verify func(context.Context) error) error {
	s := m.Container
	if !newContainerName.MatchString(s.Name) || !dockerinventory.ImageID.MatchString(m.ImageID) {
		return imageConflict("容器快照无效")
	}
	src, err := c.ImageInspect(ctx, m.Reference)
	if err != nil || src.ID != m.ImageID {
		return imageConflict("源镜像已变化")
	}
	for _, v := range s.Mounts {
		if v.Type != mount.TypeVolume || !imageVolumeName.MatchString(v.Source) || v.Target == "/" || !strings.HasPrefix(v.Target, "/") || v.VolumeOptions == nil || !v.VolumeOptions.NoCopy {
			return imageConflict("卷快照无效")
		}
		vol, err := c.VolumeInspect(ctx, v.Source, client.VolumeInspectOptions{})
		if err != nil || vol.Volume.Name != v.Source || vol.Volume.Driver != "local" || len(vol.Volume.Options) > 0 {
			return imageConflict("命名卷身份或驱动已变化")
		}
	}
	env, err := q.api.Vault.OpenConfigSource("container-env:"+server+":"+m.ImageID+":"+s.Name, s.Env)
	if err != nil {
		return err
	}
	var vars []string
	if err = json.Unmarshal([]byte(env), &vars); err != nil {
		return err
	}
	ports := network.PortSet{}
	for p := range s.Bindings {
		ports[p] = struct{}{}
	}
	if err = verify(ctx); err != nil {
		return err
	}
	created, createErr := c.ContainerCreate(ctx, client.ContainerCreateOptions{Name: s.Name, Config: &container.Config{Image: m.ImageID, Env: vars, Labels: map[string]string{"io.veyops.create-task": job}, ExposedPorts: ports}, HostConfig: &container.HostConfig{PortBindings: s.Bindings, Mounts: s.Mounts}})
	found, err := c.ContainerInspect(ctx, s.Name, client.ContainerInspectOptions{})
	if err != nil {
		if createErr != nil {
			return uncertainImage("容器创建回执未确认")
		}
		return err
	}
	v := found.Container
	if v.Config == nil || v.Config.Labels["io.veyops.create-task"] != job || v.Image != m.ImageID || created.ID != "" && created.ID != v.ID {
		return imageConflict("同名容器属于其他任务或镜像")
	}
	evidence["containerId"] = v.ID
	evidence["imageId"] = m.ImageID
	if s.Start && !v.State.Running {
		if err = verify(ctx); err != nil {
			return uncertainImage("容器已创建，权限或目标发生变化，请核查后再启动")
		}
		_, _ = c.ContainerStart(ctx, v.ID, client.ContainerStartOptions{})
		found, err = c.ContainerInspect(ctx, v.ID, client.ContainerInspectOptions{})
		if err != nil || !found.Container.State.Running {
			return uncertainImage("容器已经创建，启动结果未获确认")
		}
	}
	return nil
}
