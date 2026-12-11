package control

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

const mountReportRoute = "servers/{id}/docker-mount-reports"
const mountReportLease int64 = 45000
const mountReportFields = `id,server_name as "serverName",started_at as "startedAt",finished_at as "finishedAt",status`

func (a *API) mountReportRoutes(r chi.Router) {
	a.route(r, "GET", mountReportRoute, 200, signed, func(q *request) (any, error) {
		host, e := resourceParam(q, "id")
		if e != nil {
			return nil, e
		}
		var exists bool
		if e = q.row("select exists(select 1 from servers where id=?)", host).Scan(&exists); e != nil {
			return nil, e
		}
		if !exists {
			return nil, reject(404, "服务器不存在")
		}
		rows, e := q.rows("select "+mountReportFields+" from docker_mount_reports where server_id=? order by started_at desc,id desc limit 8", host)
		for _, r := range rows {
			showMountReport(r)
		}
		return rows, e
	})
	a.route(r, "GET", mountReportRoute+"/{report}", 200, signed, func(q *request) (any, error) {
		host, e := resourceParam(q, "id")
		if e != nil {
			return nil, e
		}
		id, e := resourceParam(q, "report")
		if e != nil {
			return nil, e
		}
		return q.mountReport(host, id)
	})
	a.direct(r, "POST", mountReportRoute, 201, operator, (*request).captureMountReport)
}
func showMountReport(r object) {
	if r["status"] == "RUNNING" && r["startedAt"].(int64)+mountReportLease <= now() {
		r["status"] = "INTERRUPTED"
	}
}
func (q *request) mountReport(host, id string) (object, error) {
	rows, e := q.rows("select "+mountReportFields+",report_json from docker_mount_reports where id=? and server_id=?", id, host)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "盘点报告不存在")
	}
	r := rows[0]
	showMountReport(r)
	r["report"] = nil
	if r["report_json"] != nil {
		r["report"], e = parseObject(r["report_json"])
	}
	delete(r, "report_json")
	return r, e
}

type mountInventory struct {
	Engine     string   `json:"engine"`
	Containers []object `json:"containers"`
	Volumes    []object `json:"volumes"`
	Notes      []string `json:"notes"`
	instances  []dockerinventory.Instance
}

func (m *mountInventory) note(k string) {
	if !slices.Contains(m.Notes, k) {
		m.Notes = append(m.Notes, k)
	}
}
func readMountInventory(ctx context.Context, c *client.Client) (*mountInventory, error) {
	before, e := c.Info(ctx, client.InfoOptions{})
	if e != nil {
		return nil, e
	}
	if before.Info.ID == "" {
		return nil, errors.New("missing engine identity")
	}
	m := &mountInventory{Engine: before.Info.ID, Volumes: []object{}, Containers: []object{}, Notes: []string{}}
	list, e := c.ContainerList(ctx, client.ContainerListOptions{All: true})
	if e != nil {
		m.note("CONTAINER_LIST")
	} else {
		if len(list.Items) > 256 {
			m.note("CONTAINER_LIMIT")
		}
		remaining := 2048
		for _, v := range list.Items[:min(len(list.Items), 256)] {
			if !dockerinventory.ContainerID.MatchString(v.ID) || len(v.Names) == 0 {
				m.note("INSPECT_PARTIAL")
				continue
			}
			name := strings.TrimPrefix(v.Names[0], "/")
			row := object{"id": v.ID, "name": name, "state": string(v.State), "hints": nil, "mounts": nil, "services": []object{}}
			if v.Mounts == nil {
				m.note("CONTAINER_INSPECT")
			} else {
				mounts := []object{}
				if len(v.Mounts) > remaining {
					m.note("MOUNT_LIMIT")
				}
				for _, p := range v.Mounts[:min(remaining, len(v.Mounts))] {
					mounts = append(mounts, object{"type": p.Type, "name": p.Name, "source": p.Source, "target": p.Destination, "rw": p.RW})
				}
				remaining -= len(mounts)
				row["mounts"] = mounts
			}
			m.Containers = append(m.Containers, row)
			m.instances = append(m.instances, dockerinventory.Instance{ID: v.ID, Name: name, Type: "DOCKER", Project: v.Labels["com.docker.compose.project"], Service: v.Labels["com.docker.compose.service"], Runtime: v.Labels["io.veyops.service"]})
		}
	}
	volumes, e := c.VolumeList(ctx, client.VolumeListOptions{})
	if e != nil {
		m.note("VOLUME_LIST")
	} else {
		if len(volumes.Warnings) > 0 {
			m.note("VOLUME_LIST")
		}
		if len(volumes.Items) > 256 {
			m.note("VOLUME_LIMIT")
		}
		for _, v := range volumes.Items[:min(len(volumes.Items), 256)] {
			m.Volumes = append(m.Volumes, object{"name": v.Name, "scope": v.Scope, "driver": v.Driver, "mountpoint": v.Mountpoint})
		}
	}
	after, e := c.Info(ctx, client.InfoOptions{})
	if e != nil {
		return nil, e
	}
	if after.Info.ID != m.Engine {
		return nil, errors.New("engine changed during inventory")
	}
	return m, nil
}

func (q *request) captureMountReport() (any, error) {
	host, e := resourceParam(q, "id")
	if e != nil {
		return nil, e
	}
	id := uuid.NewString()
	var target sshTarget
	_, e = q.write(operator, false, func(q *request) (any, error) {
		if e := q.lockMonitorSettings(); e != nil {
			return nil, e
		}
		var name string
		if e := q.row("select name from servers where id=? and is_active=1", host).Scan(&name); errors.Is(e, sql.ErrNoRows) {
			return nil, reject(404, "服务器不存在或已停用")
		} else if e != nil {
			return nil, e
		}
		var active, here int
		if e := q.row("select count(*),count(case when server_id=? then 1 end) from docker_mount_reports where status='RUNNING' and started_at>?", host, now()-mountReportLease).Scan(&active, &here); e != nil {
			return nil, e
		}
		if active >= 3 || here > 0 {
			return nil, reject(409, "已有盘点进行中，请稍后重试")
		}
		targets, e := q.fileRoster("", []string{host})
		if e != nil {
			return nil, e
		}
		target = targets[0]
		if _, e = q.exec("insert into docker_mount_reports(id,server_id,server_name,started_at,status) values(?,?,?,?,'RUNNING')", id, host, name, now()); e != nil {
			return nil, e
		}
		if _, e = q.exec("delete from docker_mount_reports where server_id=? and id not in (select id from docker_mount_reports where server_id=? order by started_at desc,id desc limit 8)", host, host); e != nil {
			return nil, e
		}
		return nil, q.audit("docker.mount-inventory", "server", host, object{"reportId": id})
	})
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(q.Context(), 19*time.Second)
	defer cancel()
	var sample *mountInventory
	if target.Nonce != "" && target.Fingerprint != "" {
		e = q.withDockerSocket(ctx, target, func(d dockerendpoint.Dial) error {
			c, e := dockerendpoint.Open(target.Socket, d)
			if e != nil {
				return e
			}
			defer c.Close()
			sample, e = readMountInventory(ctx, c)
			return e
		})
		if e != nil {
			sample = nil
		}
	}
	return q.jobTransaction(func() (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		var raw any
		status := "FAILED"
		if sample != nil {
			ts, e := q.sshTargets([]string{host})
			var p *problem
			if e != nil && !errors.As(e, &p) {
				return nil, e
			}
			if len(ts) != 1 || dockerEndpoint(ts[0]) != dockerEndpoint(target) {
				status = "INTERRUPTED"
			} else {
				if e = q.linkRuntimeInstances(host, "DOCKER", sample.instances); e != nil {
					return nil, e
				}
				for i, v := range sample.instances {
					services := []object{}
					for _, a := range v.Associations {
						if a["serviceId"] != nil {
							services = append(services, object{"id": a["serviceId"], "name": a["serviceName"], "projectId": a["projectId"], "projectName": a["projectName"], "candidate": a["candidate"] == true})
						}
					}
					sample.Containers[i]["services"] = services
				}
				// Bound the persisted report including association data.
				budget := 768*1024 - 1024
				trim := func(rows []object) []object {
					for i, r := range rows {
						budget -= len(encode(r)) + 1
						if budget < 0 {
							sample.note("OUTPUT_LIMIT")
							return rows[:i]
						}
					}
					return rows
				}
				sample.Volumes = trim(sample.Volumes)
				sample.Containers = trim(sample.Containers)
				status = "SUCCESS"
				if len(sample.Notes) > 0 {
					status = "PARTIAL"
				}
				raw = encode(sample)
			}
		}
		if _, e := q.exec("update docker_mount_reports set status=?,report_json=?,finished_at=? where id=? and status='RUNNING' and started_at>?", status, raw, now(), id, now()-mountReportLease); e != nil {
			return nil, e
		}
		return q.mountReport(host, id)
	})
}
