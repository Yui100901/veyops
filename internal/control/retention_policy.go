package control

import (
	"database/sql"
	"errors"

	"github.com/google/uuid"
)

func (q *request) retentionPolicy() (any, error) {
	query := q.URL.Query()
	for name, values := range query {
		if (name != "projectId" && name != "serviceId" && name != "environmentId") || len(values) != 1 {
			return nil, reject(400, "策略范围无效")
		}
		if _, err := uuid.Parse(values[0]); err != nil || len(values[0]) != 36 {
			return nil, reject(400, "资源标识无效")
		}
	}
	project, service, env := query.Get("projectId"), query.Get("serviceId"), query.Get("environmentId")
	if env != "" && service == "" {
		return nil, reject(400, "旧服务环境策略需要同时指定服务")
	}
	if service != "" {
		var owner string
		err := q.row("select project_id from services where id=?", service).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(404, "项目服务不存在")
		}
		if err != nil {
			return nil, err
		}
		if project != "" && owner != project {
			return nil, reject(404, "项目服务不存在")
		}
		project = owner
	}
	const prefix = "artifacts:retention"
	keys := []string{prefix}
	if project != "" {
		var exists bool
		if err := q.row("select exists(select 1 from projects where id=? and deleted_at is null)", project).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return nil, reject(404, "项目不存在")
		}
		keys = append(keys, prefix+":project:"+project)
	}
	if service != "" {
		keys = append(keys, prefix+":service:"+service)
	}
	if env != "" {
		var exists bool
		if err := q.row("select exists(select 1 from environments where id=? and project_id=?)", env, project).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return nil, reject(404, "服务环境不存在")
		}
		keys = append(keys, prefix+":"+service+":"+env)
	}
	for i := len(keys) - 1; i >= 0; i-- {
		var raw string
		err := q.row("select value_json from system_settings where key=?", keys[i]).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		policy, err := parseObject(raw)
		if err != nil {
			return nil, err
		}
		policy["inherited"] = i != len(keys)-1
		return policy, nil
	}
	return object{"maxBuilds": 20, "maxDays": 30, "inherited": len(keys) > 1}, nil
}
