package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (q *request) listParam() string {
	if q.api.Database.Dialect == "postgres" {
		return "select jsonb_array_elements_text(cast(? as jsonb))"
	}
	return "select value from json_each(?)"
}
func encode(v any) string { b, _ := json.Marshal(v); return string(b) }
func (a *API) groupRoutes(r chi.Router) {
	a.route(r, "GET", "server-groups", 200, signed, func(q *request) (any, error) {
		groups, e := q.rows("select id,name,description from server_groups order by name,id")
		if e != nil {
			return nil, e
		}
		members, e := q.rows("select m.group_id,m.server_id from server_group_members m join servers s on s.id=m.server_id where s.is_active=1 order by m.sort_order,m.created_at,m.server_id")
		if e != nil {
			return nil, e
		}
		by := map[string][]string{}
		for _, m := range members {
			k := field(m, "group_id")
			by[k] = append(by[k], field(m, "server_id"))
		}
		for _, g := range groups {
			ids := by[field(g, "id")]
			if ids == nil {
				ids = []string{}
			}
			g["serverIds"] = ids
		}
		return groups, nil
	})
	a.route(r, "POST", "server-groups", 201, admin, saveGroup)
	a.route(r, "PATCH", "server-groups/{id}", 200, admin, saveGroup)
}
func saveGroup(q *request) (any, error) {
	o, e := q.body("name", "description", "serverIds")
	if e != nil {
		return nil, e
	}
	name, desc := field(o, "name"), field(o, "description")
	raw, ok := o["serverIds"].([]any)
	if !ok || len(raw) > 100 || !validText(name, 1, 100) || !validText(desc, 0, 2000) {
		return nil, reject(400, "分组参数无效")
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, v := range raw {
		s, ok := v.(string)
		if !ok {
			return nil, reject(400, "服务器 ID 无效")
		}
		if _, e = uuid.Parse(s); e != nil {
			return nil, reject(400, "服务器 ID 无效")
		}
		if !seen[s] {
			ids = append(ids, s)
			seen[s] = true
		}
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	var count int
	if e = q.row("select count(*) from servers where is_active=1 and id in("+q.listParam()+")", encode(ids)).Scan(&count); e != nil {
		return nil, e
	}
	if count != len(ids) {
		return nil, reject(400, "部分服务器已停用或不存在")
	}
	id := chi.URLParam(q.Request, "id")
	action := "server-group.create"
	if id == "" {
		id = uuid.NewString()
		_, e = q.exec("insert into server_groups(id,name,description,created_at) values(?,?,?,?)", id, name, desc, now())
	} else {
		action = "server-group.update"
		var check string
		e = q.row("update server_groups set name=?,description=? where id=? returning id", name, desc, id).Scan(&check)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, reject(404, "分组不存在")
		}
		if e == nil {
			_, e = q.exec("delete from server_group_members where group_id=?", id)
		}
	}
	if e != nil {
		return nil, e
	}
	for i, s := range ids {
		if _, e = q.exec("insert into server_group_members(group_id,server_id,created_at,sort_order) values(?,?,?,?)", id, s, now(), i); e != nil {
			return nil, e
		}
	}
	return object{"id": id, "name": name, "description": desc, "serverIds": ids}, q.audit(action, "server-group", id, nil)
}
