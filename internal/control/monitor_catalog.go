package control

import (
	"encoding/json"

	"github.com/go-chi/chi/v5"
)

func (a *API) monitorCatalogRoutes(r chi.Router) {
	a.route(r, "GET", "service-monitors", 200, signed, (*request).monitorCatalog)
	a.route(r, "POST", "service-monitors", 201, operator, (*request).saveMonitor)
	a.route(r, "PATCH", "service-monitors/{id}", 200, operator, (*request).saveMonitor)
	a.route(r, "DELETE", "service-monitors/{id}", 200, operator, (*request).removeMonitor)
	a.route(r, "GET", "service-monitors/{id}", 200, signed, (*request).monitorDetail)
}

func (q *request) monitorCatalog() (any, error) {
	rows, err := q.monitorResources("")
	return object{"items": rows}, err
}

func (q *request) monitorDetail() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	rows, err := q.monitorResources(id)
	if err != nil {
		return nil, err
	}
	if len(rows) != 0 {
		return rows[0], nil
	}
	// Project services can open the monitor editor before a configuration exists.
	rows, err = q.rows(`select s.id,s.name,s.project_id as "projectId",s.id as "serviceId",
		p.name as "projectName",s.name as "serviceName",s.runtime_name as "runtimeName",0 as revision
		from services s join projects p on p.id=s.project_id
		where s.id=? and s.archived_at is null and p.deleted_at is null`, id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "监控资源不存在或已归档")
	}
	rows[0]["locations"] = []object{}
	return rows[0], nil
}

func (q *request) monitorResources(id string) ([]object, error) {
	query := `select m.id,m.name,m.project_id as "projectId",m.service_id as "serviceId",m.runtime_name as "runtimeName",
		m.revision,s.name as "serviceName",p.name as "projectName",l.id as location,l.server_id,h.name as host,
		l.type,l.selector_json,l.enabled,l.monitor_enabled,l.alerts_enabled,
		o.status,o.checked_at,o.message,o.instances_json
		from service_monitors m left join services s on s.id=m.service_id left join projects p on p.id=m.project_id
		left join service_log_sources l on l.monitor_id=m.id and l.removed_at is null
		left join servers h on h.id=l.server_id left join service_monitor_observations o on o.location_id=l.id
		where s.archived_at is null and p.deleted_at is null`
	args := []any{}
	if id != "" {
		query += " and m.id=?"
		args = append(args, id)
	}
	rows, err := q.rows(query+" order by m.name,m.id,h.name,l.id", args...)
	if err != nil {
		return nil, err
	}
	monitors := []object{}
	var current object
	for _, row := range rows {
		if current == nil || current["id"] != row["id"] {
			current = object{"locations": []object{}}
			for _, key := range []string{"id", "name", "projectId", "serviceId", "runtimeName", "revision", "serviceName", "projectName"} {
				current[key] = row[key]
			}
			monitors = append(monitors, current)
		}
		if row["location"] == nil {
			continue
		}
		sel, err := parseObject(row["selector_json"])
		if err != nil {
			return nil, err
		}
		observation := object{"status": "PENDING", "checkedAt": nil, "message": "等待首次采样", "instances": []any{}}
		if row["status"] != nil {
			var instances []object
			if err := json.Unmarshal([]byte(field(row, "instances_json")), &instances); err != nil {
				return nil, err
			}
			observation = object{"status": row["status"], "checkedAt": row["checked_at"], "message": row["message"], "instances": instances}
		}
		location := object{"id": row["location"], "monitorId": row["id"], "serverId": row["server_id"], "serverName": row["host"],
			"type": row["type"], "selector": sel, "logsEnabled": row["enabled"] == int64(1), "monitorEnabled": row["monitor_enabled"] == int64(1),
			"alertsEnabled": row["alerts_enabled"] == int64(1), "observation": observation}
		current["locations"] = append(current["locations"].([]object), location)
	}
	return monitors, nil
}
