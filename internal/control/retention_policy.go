package control

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/google/uuid"
)

func (q *request) retentionPolicyKeys() ([]string, error) {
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
	return keys, nil
}

func (q *request) retentionPolicy() (any, error) {
	keys, err := q.retentionPolicyKeys()
	if err != nil {
		return nil, err
	}
	return q.effectiveRetentionPolicy(keys)
}

func (q *request) configureRetentionPolicy() (any, error) {
	var policy object
	var err error
	if q.Method == http.MethodPut {
		policy, err = q.body("maxBuilds", "maxDays")
		if err != nil {
			return nil, err
		}
		if !inRange(policy["maxBuilds"], 1, 1000, true) || !inRange(policy["maxDays"], 1, 3650, true) {
			return nil, reject(400, "产物保留数量或天数无效")
		}
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	if err = q.lock("artifacts:cleanup-lock"); err != nil {
		return nil, err
	}
	keys, err := q.retentionPolicyKeys()
	if err != nil {
		return nil, err
	}
	key := keys[len(keys)-1]
	detail := object{"policy": nil}
	if policy != nil {
		detail["policy"] = policy
		_, err = q.exec("insert into system_settings(key,value_json,updated_at) values(?,?,?) on conflict(key) do update set value_json=excluded.value_json,updated_at=excluded.updated_at", key, encode(policy), now())
	} else {
		if len(keys) == 1 {
			return nil, reject(400, "全局产物保留策略需要配置限制")
		}
		_, err = q.exec("delete from system_settings where key=?", key)
	}
	if err != nil {
		return nil, err
	}
	if len(keys) > 1 {
		scope := object{}
		for name, values := range q.URL.Query() {
			scope[name] = values[0]
		}
		detail["scope"] = scope
	}
	if err = q.audit("artifact.retention.configure", "artifact-retention", key, detail); err != nil {
		return nil, err
	}
	return q.effectiveRetentionPolicy(keys)
}

func (q *request) effectiveRetentionPolicy(keys []string) (any, error) {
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
