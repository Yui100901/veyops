package control

import (
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"slices"
	"strings"
)

func (a *API) serviceRepositories(r chi.Router) {
	const route = "services/{service}/repositories"
	for _, method := range []string{"GET", "PUT"} {
		permission := signed
		if method == "PUT" {
			permission = operator
		}
		a.route(r, method, route, 200, permission, func(q *request) (any, error) {
			id := chi.URLParam(q.Request, "service")
			if q.Method == "PUT" {
				if e := q.graphLock(); e != nil {
					return nil, e
				}
			}
			scope, e := q.rows("select s.project_id from services s join projects p on p.id=s.project_id where s.id=? and s.archived_at is null and p.deleted_at is null", id)
			if e != nil {
				return nil, e
			}
			if len(scope) == 0 {
				return nil, reject(404, "服务不存在")
			}
			if q.Method == "PUT" {
				if e := q.replaceServiceRepos(id, field(scope[0], "project_id")); e != nil {
					return nil, e
				}
			}
			rows, e := q.rows(`select repository_id as "repositoryId",repo_path as "repoPath",is_primary as "isPrimary" from service_repositories where service_id=?`, id)
			if e != nil {
				return nil, e
			}
			for _, r := range rows {
				r["isPrimary"] = r["isPrimary"] == int64(1)
			}
			return rows, nil
		})
	}
}
func (q *request) replaceServiceRepos(service, project string) error {
	o, e := q.body("repositories")
	if e != nil {
		return e
	}
	rows, ok := o["repositories"].([]any)
	if !ok || len(rows) > 20 {
		return reject(400, "最多可关联 20 个仓库")
	}
	seen := map[string]bool{}
	primary := false
	if _, e = q.exec("delete from service_repositories where service_id=?", service); e != nil {
		return e
	}
	for _, raw := range rows {
		v, ok := raw.(map[string]any)
		id := field(v, "repositoryId")
		if !ok || seen[id] {
			return reject(400, "仓库关联重复或无效")
		}
		for k := range v {
			if !slices.Contains([]string{"repositoryId", "repoPath", "isPrimary"}, k) {
				return reject(400, "关联字段无效")
			}
		}
		if _, e := uuid.Parse(id); e != nil {
			return reject(400, "仓库编号无效")
		}
		seen[id] = true
		path := "."
		if raw, has := v["repoPath"]; has {
			val, ok := raw.(string)
			if !ok || !validText(val, 0, 1024) || strings.HasPrefix(val, "/") || slices.Contains(strings.Split(strings.ReplaceAll(val, "\\", "/"), "/"), "..") {
				return reject(400, "仓库子目录必须位于仓库中")
			}
			path = val
		}
		main, ok := v["isPrimary"].(bool)
		if !ok && v["isPrimary"] != nil || main && primary {
			return reject(400, "主要仓库不唯一或设置无效")
		}
		primary = primary || main
		var exists bool
		if e = q.row("select exists(select 1 from repositories where id=? and project_id=? and archived_at is null)", id, project).Scan(&exists); e != nil {
			return e
		}
		if !exists {
			return reject(400, "仓库必须可用且属于同一项目")
		}
		if _, e = q.exec("insert into service_repositories(service_id,repository_id,repo_path,is_primary) values(?,?,?,?)", service, id, path, flag(main)); e != nil {
			return e
		}
	}
	return q.audit("service.repositories.update", "service", service, nil)
}
