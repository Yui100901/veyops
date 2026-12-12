package control

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

const transferOwnerLabel = "io.veyops.app-transfer"

func (q *request) cleanupAppTransfer() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	var host, daemon, endpoint, task string
	err = q.row(`select p.server_id,p.engine_id,p.endpoint,t.id from docker_app_transfers p
		join tasks t on t.id=p.task_id where p.id=? and t.status in ('FAILED','PARTIAL_FAILED','NEEDS_ATTENTION','CANCELLED','TIMED_OUT')`, id).Scan(&host, &daemon, &endpoint, &task)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(409, "原任务须处于已终止的失败状态")
	}
	if err != nil {
		return nil, err
	}
	target, err := q.sshTargets([]string{host})
	if err != nil {
		return nil, err
	}
	if fleetEndpoint(target[0]) != endpoint || daemon == "" {
		return nil, reject(409, "源或目标连接身份已变化")
	}
	ctx, cancel := context.WithTimeout(q.Context(), 2*time.Minute)
	defer cancel()
	guard := func() error {
		if err := q.authorize(operator, false); err != nil {
			return err
		}
		current, err := q.sshTargets([]string{host})
		if err != nil {
			return err
		}
		if fleetEndpoint(current[0]) != endpoint {
			return reject(409, "源或目标连接身份已变化")
		}
		return nil
	}
	journal := func(kind, name, status string) error {
		_, err := q.exec(`insert into docker_app_transfer_items(plan_id,kind,name,status,detail,updated_at) values(?,?,?,?,'',?)
			on conflict(plan_id,kind,name) do update set status=excluded.status,detail='',updated_at=excluded.updated_at`, id, kind, name, status, now())
		return err
	}
	err = q.withDockerSocket(ctx, target[0], func(dial dockerendpoint.Dial) error {
		engine, err := dockerendpoint.Open(target[0].Socket, dial)
		if err != nil {
			return err
		}
		defer engine.Close()
		return cleanupTransferResources(ctx, engine, id, daemon, guard, journal)
	})
	if err != nil {
		var p *problem
		if errors.As(err, &p) {
			return nil, p
		}
		return nil, reject(409, "应用迁移资源清理未确认，请核查引擎及资源记录")
	}
	return object{"cleaned": true}, q.audit("app-transfer.cleanup", "task", task, object{"id": id})
}

func cleanupTransferResources(ctx context.Context, engine *client.Client, owner, daemon string, guard func() error, journal func(string, string, string) error) error {
	check := func() error {
		if err := guard(); err != nil {
			return err
		}
		info, err := engine.Info(ctx, client.InfoOptions{})
		if err != nil {
			return err
		}
		if daemon == "" || info.Info.ID != daemon {
			return reject(409, "引擎身份已变化")
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	var incomplete bool
	clean := func(kind, name string, remove func() error) error {
		if err := check(); err != nil {
			return err
		}
		// Preserve the uncertain receipt across a process stop or lost Engine reply.
		if err := journal(kind, name, "UNKNOWN"); err != nil {
			return err
		}
		err := remove()
		if err != nil && !errdefs.IsNotFound(err) {
			incomplete = true
			return nil
		}
		if err := check(); err != nil {
			return err
		}
		return journal(kind, name, "CLEANED")
	}
	containers, err := engine.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return err
	}
	changed := errors.New("资源身份已变化")
	for _, c := range containers.Items {
		label := c.Labels[transferOwnerLabel]
		if label != owner && label != "helper-"+owner {
			continue
		}
		err = clean("container", c.ID, func() error {
			if !dockerinventory.ContainerID.MatchString(c.ID) {
				return changed
			}
			live, err := engine.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
			if err != nil {
				return err
			}
			v := live.Container
			if v.ID != c.ID || v.Config == nil || v.Config.Labels[transferOwnerLabel] != label || v.State == nil {
				return changed
			}
			if v.State.Status == "running" {
				if _, err = engine.ContainerStop(ctx, c.ID, client.ContainerStopOptions{}); err != nil {
					return err
				}
				if err = check(); err != nil {
					return err
				}
			}
			_, err = engine.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{RemoveVolumes: label == "helper-"+owner})
			return err
		})
		if err != nil {
			return err
		}
	}
	volumes, err := engine.VolumeList(ctx, client.VolumeListOptions{})
	if err != nil {
		return err
	}
	for _, v := range volumes.Items {
		if v.Labels[transferOwnerLabel] != owner {
			continue
		}
		err = clean("volume", v.Name, func() error {
			if !imageVolumeName.MatchString(v.Name) {
				return changed
			}
			live, err := engine.VolumeInspect(ctx, v.Name, client.VolumeInspectOptions{})
			if err != nil {
				return err
			}
			if live.Volume.Name != v.Name || live.Volume.CreatedAt != v.CreatedAt || live.Volume.Labels[transferOwnerLabel] != owner {
				return changed
			}
			_, err = engine.VolumeRemove(ctx, v.Name, client.VolumeRemoveOptions{})
			return err
		})
		if err != nil {
			return err
		}
	}
	networks, err := engine.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return err
	}
	for _, n := range networks.Items {
		if n.Labels[transferOwnerLabel] != owner {
			continue
		}
		err = clean("network", n.Name, func() error {
			if !dockerinventory.ContainerID.MatchString(n.ID) {
				return changed
			}
			live, err := engine.NetworkInspect(ctx, n.ID, client.NetworkInspectOptions{})
			if err != nil {
				return err
			}
			if live.Network.ID != n.ID || live.Network.Labels[transferOwnerLabel] != owner {
				return changed
			}
			_, err = engine.NetworkRemove(ctx, n.ID, client.NetworkRemoveOptions{})
			return err
		})
		if err != nil {
			return err
		}
	}
	if incomplete {
		return errors.New("部分资源清理未确认")
	}
	return nil
}
