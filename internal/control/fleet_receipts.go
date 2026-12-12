package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

func fleetFinalTask(s string) bool { return terminalTask(s) || s == "SKIPPED" }

func fleetItemStatus(status, task string) string {
	if (status == "QUEUED" || status == "RUNNING") && fleetFinalTask(task) {
		return "UNKNOWN"
	}
	return status
}

func (q *request) listFleetBatches() (any, error) {
	return q.rows("select id,kind,created_at,attempt from docker_fleet_batches order by created_at desc,id desc limit 60")
}

func (q *request) downloadFleetItem() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	var task, key, owner string
	err = q.row(`select t.id,coalesce(t.log_file_key,''),t.created_by from docker_fleet_items i
		join tasks t on t.id=i.task_id where i.id=? and i.item_kind='set' and i.status='DONE' and t.status='SUCCESS' and t.deleted_at is null`, id).Scan(&task, &key, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "该条目没有可下载的镜像归档")
	}
	if err != nil {
		return nil, err
	}
	if q.user.Role != "ADMIN" && q.user.ID != owner {
		return nil, reject(403, "只能下载自己任务的镜像归档")
	}
	return openImageExport(task, key, "images-"+id+".tar.gz")
}

func (q *request) fleetDetail() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	return q.readFleetBatch(id)
}

func (q *request) readFleetBatch(id string) (any, error) {
	batches, err := q.rows(`select id,kind,attempt,expires_at as "expiresAt" from docker_fleet_batches where id=?`, id)
	if err != nil {
		return nil, err
	}
	if len(batches) == 0 {
		return nil, reject(404, "批次不存在")
	}
	batch := batches[0]
	rows, err := q.rows(`select i.*,t.status as "taskStatus" from docker_fleet_items i left join tasks t on t.id=i.task_id where i.batch_id=? order by i.server_id,i.name`, id)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		var plan struct{ Value json.RawMessage }
		if err := json.Unmarshal([]byte(field(row, "plan")), &plan); err != nil {
			return nil, err
		}
		row["resource"] = plan.Value
		delete(row, "plan")
		task := field(row, "taskStatus")
		status := fleetItemStatus(field(row, "status"), task)
		row["status"] = status
		row["canRecheck"] = q.user.Role == "ADMIN" && batch["kind"] == "CLEAN" && status == "UNKNOWN" && fleetFinalTask(task)
	}
	batch["items"] = rows
	return batch, nil
}

type fleetResource struct {
	Engine, Kind, Name, Identity string
}

type fleetObservation struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

var unknownResource = fleetObservation{"UNKNOWN", "无法核实目标引擎上的资源状态，可稍后再次复查"}

// A readback can establish the current state only. Even a verified 404 does
// not prove which process removed the resource or how much space was freed.
func inspectFleetResource(ctx context.Context, c *client.Client, p fleetResource) fleetObservation {
	engineMatches := func() bool {
		info, err := c.Info(ctx, client.InfoOptions{})
		return err == nil && p.Engine != "" && info.Info.ID == p.Engine
	}
	if !engineMatches() {
		return unknownResource
	}
	var err error
	obs := fleetObservation{"PRESENT", "已复查，目标当前存在；再次回收需要重新预检"}
	switch p.Kind {
	case "image":
		if !dockerinventory.ImageID.MatchString(p.Name) {
			return unknownResource
		}
		var im client.ImageInspectResult
		im, err = c.ImageInspect(ctx, p.Name)
		if err == nil {
			stamp, e := time.Parse(time.RFC3339Nano, im.Created)
			if e != nil || im.ID != p.Name {
				return unknownResource
			}
			tags := []string{}
			for _, tag := range im.RepoTags {
				if tag != "<none>:<none>" {
					tags = append(tags, tag)
				}
			}
			digests := append([]string{}, im.RepoDigests...)
			slices.Sort(tags)
			slices.Sort(digests)
			if selectionHash([]any{p.Engine, im.ID, tags, digests, stamp.Unix()}) != p.Identity {
				obs = fleetObservation{"CHANGED", "镜像标签或仓库摘要已变化，请重新预检"}
			}
		}
	case "volume":
		if len(p.Name) > 126 || !imageVolumeName.MatchString(p.Name) {
			return unknownResource
		}
		var vol client.VolumeInspectResult
		vol, err = c.VolumeInspect(ctx, p.Name, client.VolumeInspectOptions{})
		if err == nil {
			v := vol.Volume
			if v.Name != p.Name || v.CreatedAt == "" || v.Driver == "" || v.Scope == "" {
				return unknownResource
			}
			if selectionHash([]any{p.Engine, v.Name, v.CreatedAt, v.Driver, v.Scope, v.Options, v.Labels}) != p.Identity {
				obs = fleetObservation{"CHANGED", "同名卷当前的身份与预检不同，原删除应答仍未确认"}
			}
		}
	default:
		return unknownResource
	}
	if err != nil {
		if !errdefs.IsNotFound(err) {
			return unknownResource
		}
		obs = fleetObservation{"ABSENT", "已复查，目标当前不存在；原删除应答仍未确认"}
	}
	if !engineMatches() {
		return unknownResource
	}
	return obs
}

func (q *request) recheckFleetItem() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	if _, err = q.body(); err != nil {
		return nil, err
	}
	var batch, kind, server, name, itemKind, task, status, taskStatus, raw string
	var stamp int64
	err = q.row(`select b.id,b.kind,i.server_id,i.name,i.item_kind,coalesce(i.task_id,''),i.status,coalesce(t.status,''),i.plan,i.observed_at
		from docker_fleet_items i join docker_fleet_batches b on b.id=i.batch_id left join tasks t on t.id=i.task_id where i.id=?`, id).
		Scan(&batch, &kind, &server, &name, &itemKind, &task, &status, &taskStatus, &raw, &stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "未找到回收项")
	}
	if err != nil {
		return nil, err
	}
	if kind != "CLEAN" || !fleetFinalTask(taskStatus) || fleetItemStatus(status, taskStatus) != "UNKNOWN" {
		return nil, reject(409, "只能复查任务已结束且处置未知的回收项")
	}
	var plan struct {
		Endpoint string
		Value    fleetResource
	}
	if json.Unmarshal([]byte(raw), &plan) != nil || plan.Value.Kind != itemKind || plan.Value.Name != name || plan.Value.Identity == "" || plan.Value.Engine == "" {
		return nil, reject(409, "回收项缺少有效身份快照")
	}
	ts, err := q.sshTargets([]string{server})
	if err != nil {
		return nil, err
	}
	t := ts[0]
	if fleetEndpoint(t) != plan.Endpoint {
		return nil, reject(409, "目标服务器或凭据已变化，无法复查原端点")
	}
	ctx, cancel := context.WithTimeout(q.Context(), 20*time.Second)
	defer cancel()
	obs := unknownResource
	err = q.withDockerSocket(ctx, t, func(d dockerendpoint.Dial) error {
		c, err := dockerendpoint.Open(t.Socket, d)
		if err != nil {
			return err
		}
		defer c.Close()
		obs = inspectFleetResource(ctx, c, plan.Value)
		return nil
	})
	if err != nil {
		var p *problem
		if errors.As(err, &p) {
			return nil, p
		}
		obs = unknownResource
	}
	return q.write(admin, false, func(q *request) (any, error) {
		if err := q.frozenHost(t); err != nil {
			return nil, err
		}
		at := max(now(), stamp+1)
		r, err := q.exec(`update docker_fleet_items set status=?,message=?,observed_at=? where id=? and status=? and task_id=? and observed_at=? and plan=?
			and exists(select 1 from tasks where id=? and status=?)`, obs.Status, obs.Message, at, id, status, task, stamp, raw, task, taskStatus)
		if err != nil {
			return nil, err
		}
		if count, err := r.RowsAffected(); err != nil || count != 1 {
			return nil, reject(409, "任务或回执已变化，请刷新批次")
		}
		return obs, q.audit("docker.fleet.recheck", "docker-fleet-item", id, object{"batchId": batch, "taskId": task, "serverId": server, "engine": plan.Value.Engine, "kind": itemKind, "name": name, "identity": plan.Value.Identity, "status": obs.Status, "observedAt": at})
	})
}
