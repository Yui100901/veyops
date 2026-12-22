package control

import (
	"database/sql"
	"errors"
	"github.com/google/uuid"
	"slices"
)

type serviceEvent struct{ id, kind string }

func (q *request) serviceEvents(c serviceClaim, v runtimeReading, at int64, enabled bool) error {
	changes := serviceChanges(c.previous, v)
	deferred, e := q.rows("select e.id,e.kind,e.status from service_monitor_deferred d join service_monitor_events e on e.id=d.event_id where d.location_id=?", c.id)
	if e != nil {
		return e
	}
	confirm := unreadableState(c.previous.status) && !unreadableState(v.status)
	if len(changes) == 0 && len(deferred) == 0 && !confirm {
		return nil
	}
	var muted bool
	if enabled {
		if e = q.row("select exists(select 1 from maintenance_window_servers m join maintenance_windows w on w.id=m.window_id where m.server_id=? and w.starts_at<=? and w.ends_at>? and (w.ended_at is null or w.ended_at>?))", c.server, at, at, at).Scan(&muted); e != nil {
			return e
		}
	}
	var events []serviceEvent
	for _, change := range changes {
		level := "FAILURE"
		switch change.kind {
		case "RUNNING", "RECOVERED":
			level = "NORMAL"
		case "RESTARTED", "UNKNOWN":
			level = "WARNING"
		}
		refs := make([]object, 0, len(change.instances))
		for _, i := range change.instances {
			refs = append(refs, object{"id": i.ID, "name": i.Name})
		}
		if change.kind != "RUNNING" {
			switch {
			case muted:
				change.message += "（采样时处于维护窗口，通知已抑制）"
			case !enabled:
				change.message += "（该位置未启用告警通知）"
			}
		}
		id := uuid.NewString()
		if _, e := q.exec("insert into service_monitor_events(id,location_id,kind,status,level,message,instances_json,created_at) values(?,?,?,?,?,?,?,?)", id, c.id, change.kind, v.status, level, change.message, encode(refs), at); e != nil {
			return e
		}
		if e = q.monitorEvent(c.id, id, change.kind, v.status, level, at, muted); e != nil {
			return e
		}
		if change.kind != "RUNNING" {
			events = append(events, serviceEvent{id, change.kind})
		}
	}
	member := false
	if confirm {
		var recovery string
		for _, event := range events {
			if event.kind == "RECOVERED" {
				recovery = event.id
				break
			}
		}
		member, e = q.endServiceOutage(c, recovery, at, enabled && !muted)
		if e != nil {
			return e
		}
	}
	if muted && v.status != "RUNNING" {
		var pick string
		for _, event := range events {
			if event.kind == v.status {
				pick = event.id
				break
			}
			if pick == "" && event.kind != "RECOVERED" {
				pick = event.id
			}
		}
		if pick != "" {
			_, e = q.exec("insert into service_monitor_deferred(location_id,event_id) values(?,?) on conflict(location_id) do update set event_id=excluded.event_id", c.id, pick)
		}
		return e
	}
	if len(deferred) > 0 {
		if _, e = q.exec("delete from service_monitor_deferred where location_id=?", c.id); e != nil {
			return e
		}
	}
	if !enabled || muted {
		return nil
	}
	if len(deferred) > 0 && deferred[0]["status"] == v.status {
		d := serviceEvent{field(deferred[0], "id"), field(deferred[0], "kind")}
		if !slices.ContainsFunc(events, func(event serviceEvent) bool { return event.kind == d.kind }) {
			events = append([]serviceEvent{d}, events...)
		}
	}
	for _, event := range events {
		if event.kind == "RECOVERED" && (member || c.previous.status == "UNREACHABLE" || len(deferred) > 0) {
			continue
		}
		if event.kind == "UNREACHABLE" {
			e = q.startServiceOutage(c.server, event.id, at)
		} else {
			e = q.notifyServiceEvent(event.id, at)
		}
		if e != nil {
			return e
		}
	}
	return nil
}
func (q *request) notifyServiceEvent(id string, at int64) error {
	if !q.api.Plan.Has("notifications") {
		return nil
	}
	users, e := q.rows("select id from users where status='ACTIVE' and role in ('ADMIN','OPERATOR','VIEWER')")
	if e != nil {
		return e
	}
	for _, u := range users {
		if _, e = q.exec("insert into service_monitor_notices(id,event_id,user_id,delivered_at) values(?,?,?,?) on conflict(event_id,user_id) do nothing", uuid.NewString(), id, u["id"], at); e != nil {
			return e
		}
	}
	return nil
}
func (q *request) hasOutageMember(server, root string) (bool, error) {
	var any bool
	e := q.row("select exists(select 1"+q.liveLocations()+" and l.server_id=? and l.alerts_enabled=1 and exists(select 1 from service_monitor_events e join service_monitor_observations o on o.location_id=e.location_id where e.location_id=l.id and e.host_event_id=? and e.kind='UNREACHABLE' and e.host_recovered_at is null and o.status in ('PENDING','UNKNOWN','UNREACHABLE')))", server, root).Scan(&any)
	return any, e
}
func (q *request) startServiceOutage(server, id string, at int64) error {
	var root string
	e := q.row("insert into service_monitor_host_outages(server_id,event_id) values(?,?) on conflict(server_id) do update set event_id=service_monitor_host_outages.event_id returning event_id", server, id).Scan(&root)
	if e != nil {
		return e
	}
	if root != id {
		live, e := q.hasOutageMember(server, root)
		if e != nil {
			return e
		}
		if !live {
			root = id
			if _, e = q.exec("update service_monitor_host_outages set event_id=? where server_id=?", root, server); e != nil {
				return e
			}
		}
	}
	if _, e = q.exec("update service_monitor_events set host_event_id=? where id=?", root, id); e != nil {
		return e
	}
	if root == id {
		return q.notifyServiceEvent(id, at)
	}
	return nil
}
func (q *request) endServiceOutage(c serviceClaim, recovery string, at int64, notify bool) (bool, error) {
	var root string
	e := q.row("update service_monitor_host_outages set event_id=event_id where server_id=? returning event_id", c.server).Scan(&root)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	res, e := q.exec("update service_monitor_events set host_recovered_at=? where host_event_id=? and location_id=? and kind='UNREACHABLE' and host_recovered_at is null", at, root, c.id)
	if e != nil {
		return false, e
	}
	n, e := res.RowsAffected()
	if e != nil || n == 0 {
		return false, e
	}
	live, e := q.hasOutageMember(c.server, root)
	if e != nil || live {
		return true, e
	}
	if _, e = q.exec("delete from service_monitor_host_outages where server_id=?", c.server); e != nil || !notify {
		return true, e
	}
	if recovery != "" {
		_, e = q.exec("update service_monitor_events set host_event_id=? where id=?", root, recovery)
	} else {
		recovery = uuid.NewString()
		_, e = q.exec("insert into service_monitor_events(id,location_id,host_event_id,kind,status,level,message,instances_json,created_at) values(?,?,?,'HOST_RECOVERED','RUNNING','NORMAL','服务器 SSH 连接已恢复','[]',?)", recovery, c.id, root, at)
		if e == nil {
			e = q.monitorEvent(c.id, recovery, "HOST_RECOVERED", "RUNNING", "NORMAL", at, false)
		}
	}
	if e != nil {
		return true, e
	}
	return true, q.notifyServiceEvent(recovery, at)
}
