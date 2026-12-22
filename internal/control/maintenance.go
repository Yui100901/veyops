package control

import (
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"math"
	"strings"
)

type windowHost struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type windowLocation struct {
	ID      string `json:"id"`
	Server  string `json:"serverId"`
	Monitor string `json:"monitorId"`
	Name    string `json:"monitorName"`
	Type    string `json:"type"`
}

// Field order is part of the revision shared with the Nest preview endpoint.
type windowCoverage struct {
	Kind      string           `json:"scopeType"`
	ID        string           `json:"scopeId"`
	Name      string           `json:"scopeName"`
	Servers   []windowHost     `json:"servers"`
	Locations []windowLocation `json:"locations"`
}

func (q *request) windowCoverage(o object) (windowCoverage, error) {
	c := windowCoverage{Kind: field(o, "scopeType"), ID: field(o, "scopeId"), Servers: []windowHost{}, Locations: []windowLocation{}}
	if _, err := uuid.Parse(c.ID); err != nil || len(c.ID) != 36 {
		return c, reject(400, "范围标识无效")
	}
	table := "servers"
	var hostArg any = c.ID
	eligible := "id=? and is_active=1"
	hosts := "select h.id,h.name from servers h where h.is_active=1 and h.id=?"
	switch c.Kind {
	case "NODE":
		if !q.api.Plan.Has("nodes") {
			return c, grantDenied()
		}
		rows, e := q.rows("select name from nodes where id=? and server_id is null and state<>'REMOVED'", c.ID)
		if e != nil {
			return c, e
		}
		if len(rows) != 1 {
			return c, reject(404, "设备不存在或已移除")
		}
		c.Name = field(rows[0], "name")
		return c, nil
	case "GROUP":
		table = "server_groups"
		eligible = "id=?"
		ids, e := q.serverGroupIDs([]string{c.ID}, false)
		if e != nil {
			return c, e
		}
		hostArg = encode(ids)
		hosts = "select h.id,h.name from servers h where h.is_active=1 and h.id in (" + q.listParam() + ")"
	case "SERVER":
	default:
		return c, reject(400, "范围类型无效")
	}
	rows, e := q.rows("select name from "+table+" where "+eligible, c.ID)
	if e != nil {
		return c, e
	}
	if len(rows) == 0 {
		return c, reject(404, "服务器或分组不存在或已停用")
	}
	c.Name = field(rows[0], "name")
	rows, e = q.rows(hosts+" order by h.id", hostArg)
	if e != nil {
		return c, e
	}
	for _, r := range rows {
		c.Servers = append(c.Servers, windowHost{field(r, "id"), field(r, "name")})
	}
	rows, e = q.rows(`select l.id,l.server_id,m.id as monitor_id,m.name,l.type from service_log_sources l join service_monitors m on m.id=l.monitor_id left join projects p on p.id=m.project_id left join services s on s.id=m.service_id where p.deleted_at is null and s.archived_at is null and l.monitor_enabled=1 and l.removed_at is null and l.server_id in (select id from (`+hosts+`) eligible_hosts) order by l.id`, hostArg)
	if e != nil {
		return c, e
	}
	for _, r := range rows {
		c.Locations = append(c.Locations, windowLocation{field(r, "id"), field(r, "server_id"), field(r, "monitor_id"), field(r, "name"), field(r, "type")})
	}
	return c, nil
}
func epochMillis(v any) (int64, bool) {
	n, ok := v.(float64)
	return int64(n), ok && n >= 0 && n <= 8640000000000000 && math.Trunc(n) == n
}
func (q *request) windows(id string, at int64) ([]object, error) {
	where := "w.id=?"
	args := []any{id}
	if id == "" {
		where = `(w.ended_at is null and w.ends_at>?) or w.id in (select id from maintenance_windows where ended_at is not null or ends_at<=? order by coalesce(ended_at,ends_at) desc,id limit 100)`
		args = []any{at, at}
	}
	query := `select w.id,w.scope_type as "scopeType",w.scope_id as "scopeId",w.scope_name as "scopeName",w.reason,w.starts_at as "startsAt",w.ends_at as "endsAt",w.ended_at as "endedAt",w.created_at as "createdAt",h.server_id,h.server_name from maintenance_windows w left join maintenance_window_servers h on h.window_id=w.id where ` + where + ` order by case when w.ended_at is null and w.ends_at>? then 0 else 1 end,case when w.ended_at is null and w.ends_at>? then w.starts_at end,coalesce(w.ended_at,w.ends_at) desc,w.id,h.server_id`
	rows, e := q.rows(query, append(args, at, at)...)
	if e != nil {
		return nil, e
	}
	windows := []object{}
	for _, r := range rows {
		host := windowHost{field(r, "server_id"), field(r, "server_name")}
		delete(r, "server_id")
		delete(r, "server_name")
		if len(windows) == 0 || windows[len(windows)-1]["id"] != r["id"] {
			r["state"] = "SCHEDULED"
			if r["endedAt"] != nil || r["endsAt"].(int64) <= at {
				r["state"] = "ENDED"
			} else if r["startsAt"].(int64) <= at {
				r["state"] = "ACTIVE"
			}
			r["servers"] = []windowHost{}
			windows = append(windows, r)
		}
		if host.ID != "" {
			w := windows[len(windows)-1]
			w["servers"] = append(w["servers"].([]windowHost), host)
		}
	}
	return windows, nil
}
func (q *request) oneWindow(id string, at int64) (any, error) {
	rows, e := q.windows(id, at)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "维护窗口不存在")
	}
	return rows[0], nil
}
func (a *API) maintenanceWindows(r chi.Router) {
	a.direct(r, "POST", "maintenance-windows/impact", 201, operator, (*request).maintenanceImpact)
	a.route(r, "GET", "maintenance-windows", 200, operator, func(q *request) (any, error) { return q.windows("", now()) })
	a.route(r, "POST", "maintenance-windows/preview", 201, operator, func(q *request) (any, error) {
		o, e := q.body("scopeType", "scopeId")
		if e != nil {
			return nil, e
		}
		if e = q.graphLock(); e != nil {
			return nil, e
		}
		c, e := q.windowCoverage(o)
		if e != nil {
			return nil, e
		}
		return struct {
			windowCoverage
			Revision string `json:"revision"`
		}{c, selectionHash(c)}, nil
	})
	a.route(r, "POST", "maintenance-windows", 201, operator, func(q *request) (any, error) {
		o, e := q.body("scopeType", "scopeId", "revision", "startsAt", "endsAt", "reason")
		if e != nil {
			return nil, e
		}
		start, ok := epochMillis(o["startsAt"])
		end, okEnd := epochMillis(o["endsAt"])
		reason := strings.TrimSpace(field(o, "reason"))
		if !validText(reason, 1, 300) || !ok || !okEnd || end <= start {
			return nil, reject(400, "维护原因或时间范围无效")
		}
		if e = q.graphLock(); e != nil {
			return nil, e
		}
		c, e := q.windowCoverage(o)
		if e != nil {
			return nil, e
		}
		if selectionHash(c) != field(o, "revision") {
			return nil, reject(409, "覆盖范围已更改，请重新预览")
		}
		if c.Kind != "NODE" && len(c.Servers) == 0 {
			return nil, reject(400, "分组中没有启用的服务器")
		}
		at := now()
		if end <= at {
			return nil, reject(400, "维护窗口已过期")
		}
		id := uuid.NewString()
		if _, e = q.exec("insert into maintenance_windows(id,scope_type,scope_id,scope_name,reason,starts_at,ends_at,created_at) values(?,?,?,?,?,?,?,?)", id, c.Kind, c.ID, c.Name, reason, start, end, at); e != nil {
			return nil, e
		}
		for _, h := range c.Servers {
			if _, e = q.exec("insert into maintenance_window_servers(window_id,server_id,server_name) values(?,?,?)", id, h.ID, h.Name); e != nil {
				return nil, e
			}
		}
		if e = q.audit("maintenance_window.create", "maintenance_window", id, object{"scopeType": c.Kind, "scopeId": c.ID, "startsAt": start, "endsAt": end, "reason": reason, "serverCount": len(c.Servers)}); e != nil {
			return nil, e
		}
		return q.oneWindow(id, at)
	})
	a.route(r, "POST", "maintenance-windows/{id}/end", 201, operator, func(q *request) (any, error) {
		id, e := resourceParam(q, "id")
		if e != nil {
			return nil, e
		}
		at := now()
		result, e := q.exec("update maintenance_windows set ended_at=? where id=? and ended_at is null and ends_at>?", at, id, at)
		if e != nil {
			return nil, e
		}
		n, e := result.RowsAffected()
		if e != nil {
			return nil, e
		}
		if n > 0 {
			if e = q.audit("maintenance_window.end", "maintenance_window", id, object{}); e != nil {
				return nil, e
			}
		}
		return q.oneWindow(id, at)
	})
}
