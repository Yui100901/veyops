package control

import (
	"crypto/sha256"
	"fmt"

	"github.com/go-chi/chi/v5"
)

func (a *API) deploymentConfig(r chi.Router) {
	a.environmentConfigReads(r)
	for _, route := range []string{"deployment-targets", "deployment-targets/{id}"} {
		a.route(r, "GET", route, 200, signed, readDeploymentTargets)
	}
	const base = "services/{service}/environments/{env}/compose-templates"
	a.route(r, "GET", base, 200, signed, listCompose)
	// This read discloses template content and audits access in one transaction.
	a.direct(r, "GET", base+"/{id}", 200, operator, func(q *request) (any, error) { return q.write(operator, false, readCompose) })
}

// Fetch policy and ordered members in one database snapshot, including empty targets.
func readDeploymentTargets(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	query := `select t.id,t.name,t.description,t.strategy,t.max_parallel as "maxParallel",
		t.failure_policy as "failurePolicy",t.created_at as "createdAt",m.server_id
		from deployment_targets t left join deployment_target_servers m on m.target_id=t.id`
	var args []any
	if id != "" {
		query += " where t.id=?"
		args = append(args, id)
	}
	rows, err := q.rows(query+" order by t.created_at desc,t.id,m.sort_order,m.server_id", args...)
	if err != nil {
		return nil, err
	}
	targets := []object{}
	var target object
	for _, row := range rows {
		member := field(row, "server_id")
		if target == nil || target["id"] != row["id"] {
			target = row
			delete(target, "server_id")
			target["serverIds"] = []string{}
			targets = append(targets, target)
		}
		if member != "" {
			target["serverIds"] = append(target["serverIds"].([]string), member)
		}
	}
	if id == "" {
		return targets, nil
	}
	if len(targets) == 0 {
		return nil, reject(404, "部署目标不存在")
	}
	return targets[0], nil
}

func (q *request) composeScope() (string, string, error) {
	s, env := chi.URLParam(q.Request, "service"), chi.URLParam(q.Request, "env")
	var ok bool
	e := q.row("select exists(select 1 from services s join projects p on p.id=s.project_id join environments e on e.project_id=p.id where s.id=? and e.id=? and s.archived_at is null and e.archived_at is null and p.deleted_at is null)", s, env).Scan(&ok)
	if e == nil && !ok {
		e = reject(404, "服务环境不存在")
	}
	return s, env, e
}
func listCompose(q *request) (any, error) {
	service, env, e := q.composeScope()
	if e != nil {
		return nil, e
	}
	rows, e := q.rows(`select id,version,checksum,created_by as "createdBy",created_at as "createdAt" from service_compose_templates where service_id=? and environment_id=? order by version desc limit 100`, service, env)
	if e != nil {
		return nil, e
	}
	var revision any = 0
	for _, r := range rows {
		if r["checksum"] == nil {
			r["source"] = "ARCHIVE"
			delete(r, "checksum")
		} else {
			r["source"] = "SERVICE_ENVIRONMENT"
			r["path"] = "compose.yaml"
		}
	}
	if len(rows) > 0 {
		revision = rows[0]["version"]
	}
	return object{"revision": revision, "versions": rows}, nil
}
func readCompose(q *request) (any, error) {
	service, env, e := q.composeScope()
	if e != nil {
		return nil, e
	}
	id := chi.URLParam(q.Request, "id")
	rows, e := q.rows("select id,version,checksum,content from service_compose_templates where service_id=? and environment_id=? and id=? and checksum is not null", service, env, id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "没有可读取的 Compose 模板")
	}
	row := rows[0]
	s := field(row, "content")
	if s == "" || len(s) > 256<<10 || fmt.Sprintf("%x", sha256.Sum256([]byte(s))) != row["checksum"] {
		return nil, reject(409, "服务环境 Compose 模板版本缺失或未通过校验")
	}
	row["path"] = "compose.yaml"
	row["source"] = "SERVICE_ENVIRONMENT"
	return row, q.audit("service-environment.compose.read", "service", service, object{"environmentId": env, "version": row["version"]})
}
