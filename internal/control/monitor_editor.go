package control

import (
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

func monitorEditorLocations(raw any, create bool) (collection, error) {
	list, ok := raw.([]any)
	if !ok || len(list) > 100 || create && len(list) == 0 {
		return collection{}, reject(400, "请核对监控位置数量")
	}
	for _, item := range list {
		loc := obj(item)
		if !known(loc, "id", "serverId", "type", "selector", "logsEnabled", "monitorEnabled", "alertsEnabled") {
			return collection{}, reject(400, "无效监控位置")
		}
		for _, key := range []string{"id", "serverId"} {
			if key == "id" && loc[key] == nil {
				continue
			}
			id := field(loc, key)
			if len(id) != 36 || uuid.Validate(id) != nil {
				return collection{}, reject(400, "无效监控位置标识")
			}
		}
		// Persist only the fields belonging to the selected matcher.
		rawSelector := obj(loc["selector"])
		sel := object{"kind": rawSelector["kind"]}
		switch field(rawSelector, "kind") {
		case "CONTAINER_NAME":
			sel["name"] = rawSelector["name"]
		case "COMPOSE_SERVICE":
			sel["project"], sel["service"] = rawSelector["project"], rawSelector["service"]
		case "SYSTEMD_UNIT":
			sel["unit"] = rawSelector["unit"]
		}
		loc["selector"] = sel
	}
	return parseLogCollection(object{"locations": list})
}

func (q *request) saveMonitor() (any, error) {
	create := q.Method == "POST"
	keys := []string{"name", "locations", "expectedRevision"}
	if create {
		keys = []string{"name", "locations", "projectId", "serviceId"}
	}
	b, err := q.body(keys...)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(field(b, "name"))
	if (create || b["name"] != nil) && (name == "" || utf8.RuneCountInString(field(b, "name")) > 100) {
		return nil, reject(400, "请输入有效的监控名称")
	}
	var id string
	var revision int64
	if create {
		for _, key := range []string{"projectId", "serviceId"} {
			value := field(b, key)
			if b[key] != nil && (len(value) != 36 || uuid.Validate(value) != nil) {
				return nil, reject(400, "无效资源标识")
			}
		}
		if (b["projectId"] == nil) != (b["serviceId"] == nil) {
			return nil, reject(400, "关联项目服务需要同时指定项目和服务")
		}
		id = field(b, "serviceId")
		if id == "" {
			id = uuid.NewString()
		}
	} else {
		id, err = resourceParam(q, "id")
		if err != nil {
			return nil, err
		}
		if !inRange(b["expectedRevision"], 0, 1<<53-1, true) {
			return nil, reject(400, "无效监控修订号")
		}
		revision = int64(b["expectedRevision"].(float64))
	}
	raw, hasLocations := b["locations"]
	var config collection
	if create || hasLocations {
		config, err = monitorEditorLocations(raw, create)
		if err != nil {
			return nil, err
		}
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	old, err := q.rows(`select m.* from `+q.monitorView()+` m where m.id=?`, id)
	if err != nil {
		return nil, err
	}
	conflict := reject(409, "监控配置已存在或已更改，请重新载入")
	if len(old) > 0 && (create || old[0]["revision"] != revision) {
		return nil, conflict
	}
	var services []object
	if !q.monitorProjects() && b["serviceId"] != nil {
		return nil, reject(403, "当前安装不支持项目服务关联")
	}
	if q.monitorProjects() {
		services, err = q.rows(`select s.id,s.name,s.project_id,s.runtime_name from services s join projects p on p.id=s.project_id
		where s.id=? and s.archived_at is null and p.deleted_at is null`, id)
		if err != nil {
			return nil, err
		}
	}
	var service object
	if len(services) > 0 {
		service = services[0]
	}
	if b["serviceId"] != nil && b["projectId"] != service["project_id"] || !create && len(old) == 0 && service == nil {
		return nil, reject(404, "监控资源或关联的项目服务不存在")
	}
	monitor := object{"project_id": service["project_id"], "service_id": service["id"], "runtime_name": service["runtime_name"]}
	action := "service_monitor.create"
	var changed int64
	if len(old) > 0 {
		monitor = old[0]
		action = "service_monitor.update"
		if name == "" {
			name = field(monitor, "name")
		}
		result, err := q.exec("update service_monitors set name=?,revision=revision+1 where id=? and revision=?", name, id, revision)
		if err != nil {
			return nil, err
		}
		changed, err = result.RowsAffected()
		if err != nil {
			return nil, err
		}
	} else {
		if revision != 0 {
			return nil, conflict
		}
		if name == "" {
			name = field(service, "name")
		}
		result, err := q.exec("insert into service_monitors(id,name,project_id,service_id,runtime_name,revision) values(?,?,?,?,?,1) on conflict(id) do nothing", id, name, monitor["project_id"], monitor["service_id"], monitor["runtime_name"])
		if err != nil {
			return nil, err
		}
		changed, err = result.RowsAffected()
		if err != nil {
			return nil, err
		}
	}
	if changed != 1 {
		return nil, conflict
	}
	if hasLocations {
		settings, err := q.replaceMonitorLocations(id, monitor["project_id"], monitor["service_id"], field(monitor, "runtime_name"), config)
		if err != nil {
			return nil, err
		}
		if service != nil {
			if _, err = q.exec("update services set log_settings_json=?,revision=revision+1,updated_at=? where id=?", encode(settings), now(), id); err != nil {
				return nil, err
			}
		}
	}
	if err = q.audit(action, "service_monitor", id, object{"projectId": monitor["project_id"], "serviceId": monitor["service_id"]}); err != nil {
		return nil, err
	}
	result, err := q.monitorResources(id)
	if err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, conflict
	}
	return result[0], nil
}
