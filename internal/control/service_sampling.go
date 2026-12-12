package control

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
)

const activeServiceLocations = ` from service_log_sources l join service_monitors m on m.id=l.monitor_id join servers h on h.id=l.server_id left join services s on s.id=m.service_id left join projects p on p.id=m.project_id where l.monitor_enabled=1 and l.removed_at is null and h.is_active=1 and s.archived_at is null and p.deleted_at is null`

type serviceClaim struct {
	id, server, lease, key, kind, runtime string
	target                                sshTarget
	sel                                   selector
	previous                              runtimeReading
}

func (q *request) serviceLocation(id string) (object, error) {
	rows, e := q.rows(`select l.id,l.server_id,l.monitor_id,l.selector_json,l.type,l.alerts_enabled,m.runtime_name,h.host,h.port,h.username,h.host_key_fingerprint,h.docker_socket_path,h.credential_id,(select nonce from credentials c where c.id=h.credential_id and c.status='ACTIVE') as nonce`+activeServiceLocations+" and l.id=?", id)
	if e != nil || len(rows) == 0 {
		return nil, e
	}
	return rows[0], nil
}
func serviceKey(r object) string {
	return selectionHash([]any{r["server_id"], r["monitor_id"], r["selector_json"], r["type"], r["runtime_name"], r["host"], r["port"], r["username"], r["host_key_fingerprint"], r["docker_socket_path"], r["credential_id"], r["nonce"]})
}
func (q *request) claimService(id string, force bool) (*serviceClaim, error) {
	var c *serviceClaim
	_, e := q.jobTransaction(func() (any, error) {
		if e := q.lockMonitorSettings(); e != nil {
			return nil, e
		}
		r, e := q.serviceLocation(id)
		if e != nil || r == nil {
			return nil, e
		}
		at := now()
		var total, here int
		if e = q.row("select count(*),count(case when l.server_id=? then 1 end) from service_monitor_observations o join service_log_sources l on l.id=o.location_id where o.lease_until>?", r["server_id"], at).Scan(&total, &here); e != nil {
			return nil, e
		}
		if total >= 3 || here > 0 {
			if force {
				return nil, reject(409, "正在采样，请稍后刷新")
			}
			return nil, nil
		}
		if _, e = q.exec("insert into service_monitor_observations(location_id,status,message,instances_json,config_key,next_at,lease_until) values(?,'PENDING','等待首次采样','[]','',0,0) on conflict(location_id) do nothing", id); e != nil {
			return nil, e
		}
		cond := ""
		args := []any{}
		if !force {
			cond = " and next_at<=?"
			args = append(args, at)
		}
		lease := uuid.NewString()
		rows, e := q.rows("update service_monitor_observations set lease=?,lease_until=? where location_id=? and lease_until<=?"+cond+" returning status,message,instances_json,config_key", append([]any{lease, at + 60000, id, at}, args...)...)
		if e != nil || len(rows) == 0 {
			return nil, e
		}
		x := serviceClaim{id: id, server: field(r, "server_id"), kind: field(r, "type"), runtime: field(r, "runtime_name"), key: serviceKey(r), lease: lease, previous: serviceState("PENDING")}
		if e = json.Unmarshal([]byte(field(r, "selector_json")), &x.sel); e != nil {
			return nil, e
		}
		if x.key == rows[0]["config_key"] {
			x.previous.status = field(rows[0], "status")
			x.previous.message = field(rows[0], "message")
			if e = json.Unmarshal([]byte(field(rows[0], "instances_json")), &x.previous.instances); e != nil {
				return nil, e
			}
		}
		if field(r, "nonce") != "" && field(r, "host_key_fingerprint") != "" {
			x.target = sshTarget{ID: x.server, Host: field(r, "host"), Port: int(r["port"].(int64)), Username: field(r, "username"), Fingerprint: field(r, "host_key_fingerprint"), Socket: field(r, "docker_socket_path"), CredentialID: field(r, "credential_id"), Nonce: field(r, "nonce")}
		}
		c = &x
		return nil, nil
	})
	return c, e
}
func (q *request) finishService(c serviceClaim, v runtimeReading, at int64) error {
	_, e := q.jobTransaction(func() (any, error) {
		if e := q.lockMonitorSettings(); e != nil {
			return nil, e
		}
		// Follow configuration writers' location-row lock before accepting the observation.
		if _, e := q.exec("update service_log_sources set id=id where id=?", c.id); e != nil {
			return nil, e
		}
		r, e := q.serviceLocation(c.id)
		if e != nil {
			return nil, e
		}
		if r == nil || serviceKey(r) != c.key {
			_, e = q.exec("update service_monitor_observations set lease=null,lease_until=0,next_at=0 where location_id=? and lease=?", c.id, c.lease)
			return nil, e
		}
		next := at + 30000
		if v.status == "UNKNOWN" || v.status == "UNREACHABLE" {
			next = at + 60000
		}
		res, e := q.exec("update service_monitor_observations set status=?,message=?,instances_json=?,checked_at=?,config_key=?,next_at=?,lease=null,lease_until=0 where location_id=? and lease=? and lease_until>?", v.status, v.message, encode(v.instances), at, c.key, next, c.id, c.lease, at)
		if e != nil {
			return nil, e
		}
		count, e := res.RowsAffected()
		if e != nil || count != 1 {
			return nil, e
		}
		return nil, q.serviceEvents(c, v, at, r["alerts_enabled"] == int64(1))
	})
	return e
}
func (q *request) sampleServiceIDs(ids []string, force bool) error {
	var group errgroup.Group
	group.SetLimit(3)
	for _, id := range ids {
		if q.Context().Err() != nil {
			break
		}
		group.Go(func() error {
			child := request{Request: q.Request.Clone(q.Context()), api: q.api}
			c, e := child.claimService(id, force)
			if e != nil || c == nil {
				return e
			}
			v := serviceState("UNKNOWN")
			if c.sel.valid(c.kind, c.runtime) {
				v = child.readService(*c)
			}
			return child.finishService(*c, v, now())
		})
	}
	return group.Wait()
}
func (a *API) SampleServices(ctx context.Context, at int64) error {
	req, e := http.NewRequestWithContext(ctx, "GET", "/", nil)
	if e != nil {
		return e
	}
	q := request{api: a, Request: req}
	// Select one due location per host before applying the global limit.
	rows, e := q.rows(`select id from (select l.id,coalesce(o.next_at,0) as due,row_number() over(partition by l.server_id order by coalesce(o.next_at,0),l.id) as place from service_log_sources l join service_monitors m on m.id=l.monitor_id join servers h on h.id=l.server_id left join projects p on p.id=m.project_id left join services s on s.id=m.service_id left join service_monitor_observations o on o.location_id=l.id where h.is_active=1 and l.removed_at is null and l.monitor_enabled=1 and p.deleted_at is null and s.archived_at is null and coalesce(o.next_at,0)<=? and coalesce(o.lease_until,0)<=? and not exists(select 1 from service_monitor_observations live join service_log_sources busy on busy.id=live.location_id where busy.server_id=l.server_id and live.lease_until>?)) candidates where place=1 order by due,id limit 3`, at, at, at)
	if e != nil {
		return e
	}
	ids := []string{}
	for _, r := range rows {
		ids = append(ids, field(r, "id"))
	}
	return q.sampleServiceIDs(ids, false)
}
func (a *API) serviceSampling(r chi.Router) {
	a.route(r, "GET", "service-monitor-queues", 200, operator, (*request).samplingQueueMetrics)
	a.direct(r, "POST", "service-monitors/{id}/refresh", 201, operator, func(q *request) (any, error) {
		id, e := resourceParam(q, "id")
		if e != nil {
			return nil, e
		}
		var exists bool
		if e = q.row(`select exists(select 1 from service_monitors m left join projects p on p.id=m.project_id left join services s on s.id=m.service_id where m.id=? and p.deleted_at is null and s.archived_at is null union all select 1 from services s join projects p on p.id=s.project_id where s.id=? and s.archived_at is null and p.deleted_at is null)`, id, id).Scan(&exists); e != nil {
			return nil, e
		}
		if !exists {
			return nil, reject(404, "服务监控不存在")
		}
		sql := "select l.id,l.server_id" + activeServiceLocations + " and m.id=?"
		args := []any{id}
		loc := q.URL.Query().Get("locationId")
		if loc != "" {
			if uuid.Validate(loc) != nil {
				return nil, reject(400, "监控位置无效")
			}
			sql += " and l.id=?"
			args = append(args, loc)
		}
		rows, e := q.rows(sql+" order by l.server_id,l.id", args...)
		if e != nil {
			return nil, e
		}
		if loc != "" && len(rows) == 0 {
			return nil, reject(404, "该监控位置不存在或已停用")
		}
		ids := []string{}
		hosts := map[string][]string{}
		for _, row := range rows {
			pos := field(row, "id")
			host := field(row, "server_id")
			ids = append(ids, pos)
			hosts[host] = append(hosts[host], pos)
		}
		// Manual refresh processes all selected positions on each host in order.
		var g errgroup.Group
		g.SetLimit(3)
		for _, positions := range hosts {
			g.Go(func() error {
				for _, pos := range positions {
					if e := q.sampleServiceIDs([]string{pos}, true); e != nil {
						return e
					}
				}
				return nil
			})
		}
		if e = g.Wait(); e != nil {
			return nil, e
		}
		return object{"items": ids}, nil
	})
}
