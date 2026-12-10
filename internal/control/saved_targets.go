package control

import (
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"slices"
	"strings"
)

const targetCols = `id,name,tags_json,include_json,exclude_json,revision,created_by as "createdBy",confirmed_at as "confirmedAt"`

func normalizeTargets(rows []object) ([]object, error) {
	for _, r := range rows {
		for db, api := range map[string]string{"tags_json": "tags", "include_json": "includeServerIds", "exclude_json": "excludeServerIds"} {
			var values []string
			if e := json.Unmarshal([]byte(field(r, db)), &values); e != nil {
				return nil, e
			}
			r[api] = values
			delete(r, db)
		}
	}
	return rows, nil
}
func (a *API) savedTargets(r chi.Router) {
	a.route(r, "GET", "saved-targets", 200, operator, func(q *request) (any, error) {
		rows, e := q.rows("select " + targetCols + " from saved_targets order by name,id")
		if e != nil {
			return nil, e
		}
		return normalizeTargets(rows)
	})
	a.route(r, "POST", "saved-targets", 201, operator, saveTarget)
	a.route(r, "PATCH", "saved-targets/{id}", 200, operator, saveTarget)
	a.route(r, "DELETE", "saved-targets/{id}", 200, operator, saveTarget)
}
func targetStrings(value any, tags bool) ([]string, error) {
	out := []string{}
	if value == nil {
		return out, nil
	}
	items, ok := value.([]any)
	limit := 100
	if tags {
		limit = 30
	}
	if !ok || len(items) > limit {
		return nil, reject(400, "目标条件列表无效")
	}
	for _, v := range items {
		s, ok := v.(string)
		if !ok {
			return nil, reject(400, "目标条件无效")
		}
		if tags {
			if !validText(s, 1, 100) || strings.TrimSpace(s) == "" {
				return nil, reject(400, "标签无效")
			}
			s = strings.TrimSpace(s)
		} else if _, e := uuid.Parse(s); e != nil || len(s) != 36 {
			return nil, reject(400, "服务器 ID 无效")
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
func saveTarget(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	keys := []string{"name", "tags", "includeServerIds", "excludeServerIds"}
	if id != "" {
		keys = append(keys, "expectedRevision")
	}
	o, e := q.body(keys...)
	if e != nil {
		return nil, e
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	action := "create"
	revision := int64(1)
	if id != "" {
		rows, e := q.rows("select "+targetCols+" from saved_targets where id=?", id)
		if e != nil {
			return nil, e
		}
		if len(rows) == 0 {
			return nil, reject(404, "常用目标已被删除或不存在，请重新选择")
		}
		r := rows[0]
		if q.user.Role != "ADMIN" && q.user.ID != r["createdBy"] {
			return nil, reject(403, "仅创建者和管理员可管理此常用目标")
		}
		if q.Method == "DELETE" {
			if _, e = q.exec("delete from saved_targets where id=?", id); e != nil {
				return nil, e
			}
			return nil, q.audit("saved_target.delete", "saved_target", id, nil)
		}
		rev, ok := o["expectedRevision"].(float64)
		if !ok || rev < 1 || float64(int64(rev)) != rev {
			return nil, reject(400, "修订号无效")
		}
		revision = r["revision"].(int64) + 1
		if rev != float64(revision-1) {
			return nil, reject(409, "条件已被修改，请刷新后再编辑")
		}
		action = "update"
	} else {
		id = uuid.NewString()
	}
	name := strings.TrimSpace(field(o, "name"))
	tags, e := targetStrings(o["tags"], true)
	if e != nil {
		return nil, e
	}
	include, e := targetStrings(o["includeServerIds"], false)
	if e != nil {
		return nil, e
	}
	exclude, e := targetStrings(o["excludeServerIds"], false)
	if e != nil {
		return nil, e
	}
	if name == "" || !validText(field(o, "name"), 1, 120) || len(tags)+len(include) == 0 {
		return nil, reject(400, "请填写名称，并选择至少一个标签或包含的服务器")
	}
	ids := slices.Concat(include, exclude)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > 0 {
		var known int
		if e = q.row("select count(*) from servers where id in("+q.listParam()+")", encode(ids)).Scan(&known); e != nil {
			return nil, e
		}
		if known != len(ids) {
			return nil, reject(400, "包含或排除的服务器不存在")
		}
	}
	if action == "create" {
		_, e = q.exec("insert into saved_targets(id,name,tags_json,include_json,exclude_json,revision,created_by) values(?,?,?,?,?,1,?)", id, name, encode(tags), encode(include), encode(exclude), q.user.ID)
	} else {
		_, e = q.exec("update saved_targets set name=?,tags_json=?,include_json=?,exclude_json=?,revision=? where id=?", name, encode(tags), encode(include), encode(exclude), revision, id)
	}
	if e != nil {
		return nil, e
	}
	rows, e := q.rows("select "+targetCols+" from saved_targets where id=?", id)
	if e != nil {
		return nil, e
	}
	rows, e = normalizeTargets(rows)
	if e != nil {
		return nil, e
	}
	return rows[0], q.audit("saved_target."+action, "saved_target", id, object{"revision": revision})
}
