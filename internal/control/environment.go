package control

import (
	"database/sql"
	"errors"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"regexp"
	"strings"
)

const setSelect = `select e.id,e.project_id as "projectId",e.name,e.description,e.revision,e.archived_at as "archivedAt",e.created_at as "createdAt",e.updated_at as "updatedAt" from project_environment_sets e join projects p on p.id=e.project_id where p.deleted_at is null and p.id=?`
const externalVariableTypes = "('API_KEY','API_SECRET','CUSTOM_SECRET','USERNAME_PASSWORD')"

var variableName = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]{0,127}$")

func (q *request) environment(project, id string, variables bool) (object, error) {
	rows, e := q.rows(setSelect+" and e.id=?", project, id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "变量集合不存在")
	}
	set := rows[0]
	if variables {
		items, e := q.rows(`select v.id,v.key,case when v.is_secret=0 then v.value_text end as value,v.is_secret,v.description,c.type from project_environment_set_variables v left join credentials c on c.id=v.credential_id where v.environment_set_id=? order by v.key`, id)
		if e != nil {
			return nil, e
		}
		for _, r := range items {
			secret := r["is_secret"] == int64(1)
			r["isSecret"] = secret
			if secret {
				source := "CREDENTIAL"
				if r["type"] == "ENVIRONMENT_VARIABLE" {
					source = "VALUE"
				}
				r["secretSource"] = source
			}
			delete(r, "is_secret")
			delete(r, "type")
		}
		set["variables"] = items
	}
	return set, nil
}
func (a *API) environmentRoutes(r chi.Router) {
	const base = "projects/{project}/environment-sets"
	a.route(r, "GET", base, 200, signed, func(q *request) (any, error) {
		id := chi.URLParam(q.Request, "project")
		if e := q.project(id); e != nil {
			return nil, e
		}
		return q.rows(setSelect+" and e.archived_at is null order by e.name,e.id", id)
	})
	a.route(r, "GET", base+"/{id}", 200, signed, func(q *request) (any, error) {
		return q.environment(chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "id"), true)
	})
	a.route(r, "GET", base+"/credential-options", 200, admin, func(q *request) (any, error) {
		if e := q.project(chi.URLParam(q.Request, "project")); e != nil {
			return nil, e
		}
		return q.rows("select id,name,type from credentials where status='ACTIVE' and type in " + externalVariableTypes + " order by name,id")
	})
	a.route(r, "POST", base, 201, operator, saveEnvironment)
	a.route(r, "PATCH", base+"/{id}", 200, operator, saveEnvironment)
	a.route(r, "DELETE", base+"/{id}", 200, operator, saveEnvironment)
	a.route(r, "POST", base+"/{id}/variables/{key}/reveal", 201, admin, func(q *request) (any, error) {
		project, id, key := chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "id"), chi.URLParam(q.Request, "key")
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		var enc secrets.Envelope
		var revision int
		e := q.row("select c.ciphertext,c.nonce,c.auth_tag,e.revision from project_environment_set_variables v join project_environment_sets e on e.id=v.environment_set_id join projects p on p.id=e.project_id join credentials c on c.id=v.credential_id where p.id=? and p.deleted_at is null and e.id=? and e.archived_at is null and v.key=? and v.is_secret=1 and c.status='ACTIVE'", project, id, key).Scan(&enc.Ciphertext, &enc.Nonce, &enc.Tag, &revision)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, reject(404, "敏感变量不存在")
		}
		if e != nil {
			return nil, e
		}
		secret, e := q.api.Vault.Open(enc)
		if e != nil {
			return nil, e
		}
		for _, k := range []string{"value", "secret", "password", "apiKey", "token"} {
			if v, ok := secret[k]; ok {
				return object{"value": v}, q.audit("environment_set.variable.reveal", "environment_set", id, object{"projectId": project, "key": key, "revision": revision})
			}
		}
		return nil, reject(400, "关联凭据没有可用的变量值")
	})
}
func saveEnvironment(q *request) (any, error) {
	project, id := chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "id")
	keys := []string{"name", "description", "variables"}
	if id != "" {
		keys = append(keys, "expectedRevision")
	}
	if q.Method == "DELETE" {
		keys = []string{"expectedRevision"}
	}
	o, e := q.body(keys...)
	if e != nil {
		return nil, e
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	if e = q.project(project); e != nil {
		return nil, e
	}
	return q.saveSet(project, id, o)
}
func (q *request) saveSet(project, id string, o object) (any, error) {
	var e error
	action := "create"
	name, desc := "", ""
	t := now()
	revision := int64(1)
	if id != "" {
		set, e := q.environment(project, id, false)
		if e != nil {
			return nil, e
		}
		if set["archivedAt"] != nil {
			return nil, reject(404, "变量集合已归档")
		}
		expected, ok := o["expectedRevision"].(float64)
		revision = set["revision"].(int64)
		if !ok || expected < 1 || float64(int64(expected)) != expected {
			return nil, reject(400, "请输入有效修订号")
		}
		if float64(revision) != expected {
			return nil, &problem{status: 409, message: "变量集合已被其他操作更新", details: object{"currentRevision": revision}}
		}
		revision++
		name, desc = field(set, "name"), field(set, "description")
		action = "update"
		if q.Method == "DELETE" {
			if _, e = q.exec("update project_environment_sets set archived_at=?,updated_at=?,revision=? where id=?", t, t, revision, id); e != nil {
				return nil, e
			}
			return object{"id": id, "archivedAt": t, "revision": revision}, q.audit("environment_set.archive", "environment_set", id, object{"projectId": project, "revision": revision})
		}
	} else {
		id = uuid.NewString()
	}
	if v, ok := o["name"]; ok {
		s, ok := v.(string)
		if !ok || !validText(s, 1, 100) {
			return nil, reject(400, "请输入变量集合名称")
		}
		name = strings.TrimSpace(s)
	}
	if name == "" {
		return nil, reject(400, "请输入变量集合名称")
	}
	if v, ok := o["description"]; ok {
		s, ok := v.(string)
		if !ok || !validText(s, 0, 2000) {
			return nil, reject(400, "变量集合描述无效")
		}
		desc = s
	}
	if action == "create" {
		_, e = q.exec("insert into project_environment_sets(id,project_id,name,description,revision,created_at,updated_at) values(?,?,?,?,1,?,?)", id, project, name, desc, t, t)
	} else {
		_, e = q.exec("update project_environment_sets set name=?,description=?,revision=?,updated_at=? where id=?", name, desc, revision, t, id)
	}
	if e != nil {
		return nil, e
	}
	if v, ok := o["variables"]; ok {
		items, ok := v.([]any)
		if !ok || len(items) > 100 {
			return nil, reject(400, "变量列表无效")
		}
		if e = q.saveVariables(id, items); e != nil {
			return nil, e
		}
	}
	result, e := q.environment(project, id, true)
	if e != nil {
		return nil, e
	}
	return result, q.audit("environment_set."+action, "environment_set", id, object{"projectId": project, "revision": revision, "variableCount": len(result["variables"].([]object))})
}
func (q *request) saveVariables(id string, items []any) error {
	rows, e := q.rows("select * from project_environment_set_variables where environment_set_id=?", id)
	if e != nil {
		return e
	}
	previous := map[string]object{}
	for _, r := range rows {
		previous[field(r, "key")] = r
	}
	if _, e = q.exec("delete from project_environment_set_variables where environment_set_id=?", id); e != nil {
		return e
	}
	seen := map[string]bool{}
	for i, raw := range items {
		invalid := func(key, code, msg string) error {
			return &problem{status: 400, message: msg, details: object{"fieldErrors": []object{{"path": []any{"variables", i, key}, "code": code, "message": msg}}}}
		}
		row, ok := raw.(map[string]any)
		key := field(row, "key")
		if !ok || !variableName.MatchString(key) {
			return invalid("key", "INVALID_VALUE", "请输入有效的环境变量名")
		}
		if strings.HasPrefix(strings.ToUpper(key), "VEYOPS_") {
			return invalid("key", "RESERVED_KEY", "该名称由系统保留")
		}
		if seen[key] {
			return invalid("key", "DUPLICATE_KEY", "变量名称重复")
		}
		seen[key] = true
		old := previous[key]
		var reference, value any
		desc := field(old, "description")
		secret := false
		if v, ok := row["isSecret"]; ok {
			var valid bool
			secret, valid = v.(bool)
			if !valid {
				return invalid("isSecret", "INVALID_VALUE", "敏感标记应为布尔值")
			}
		}
		if v, ok := row["description"]; ok {
			s, ok := v.(string)
			if !ok || !validText(s, 0, 1000) {
				return invalid("description", "INVALID_VALUE", "变量描述无效")
			}
			desc = s
		}
		v, hasValue := row["value"]
		s, valid := v.(string)
		if hasValue && (!valid || !validText(s, 0, 65536) || strings.ContainsRune(s, 0)) {
			return invalid("value", "INVALID_VALUE", "变量值无效")
		}
		cred, bind := row["credentialId"]
		keep, retain := row["keepSecret"]
		if retain && keep != true {
			return invalid("keepSecret", "INVALID_VALUE", "保留操作应为 true")
		}
		if secret {
			if flag(hasValue)+flag(bind)+flag(retain) != 1 || s == "••••••••••••" {
				return invalid("value", "INVALID_VALUE", "请指定敏感值、凭据或保留原值中的一种")
			}
			switch {
			case retain:
				reference = old["credential_id"]
				if old["is_secret"] != int64(1) || reference == nil {
					return invalid("value", "INVALID_VALUE", "该键没有可以保留的敏感值")
				}
			case bind:
				if q.user.Role != "ADMIN" {
					return reject(403, "只有管理员可以绑定新凭据")
				}
				cid, ok := cred.(string)
				if !ok {
					return invalid("credentialId", "INVALID_VALUE", "请选择有效的凭据")
				}
				var found bool
				if e = q.row("select exists(select 1 from credentials where id=? and status='ACTIVE' and type in "+externalVariableTypes+")", cid).Scan(&found); e != nil {
					return e
				}
				if !found {
					return invalid("credentialId", "INVALID_VALUE", "凭据不可用")
				}
				reference = cid
			default:
				enc, e := q.api.Vault.Seal(map[string]string{"value": s})
				if e != nil {
					return e
				}
				reference = uuid.NewString()
				if _, e = q.exec("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,key_version,status,created_by,created_at,updated_at) values(?,?,'ENVIRONMENT_VARIABLE',?,?,?,'v1','ACTIVE',?,?,?)", reference, key, enc.Ciphertext, enc.Nonce, enc.Tag, q.user.ID, now(), now()); e != nil {
					return e
				}
			}
		} else {
			if !hasValue || bind || retain {
				return invalid("value", "INVALID_VALUE", "请输入普通变量的值")
			}
			value = s
		}
		vid, created, updated := old["id"], old["created_at"], old["updated_at"]
		if vid == nil {
			vid = uuid.NewString()
			created = now()
		}
		if old == nil || old["value_text"] != value || old["credential_id"] != reference || old["description"] != desc {
			updated = now()
		}
		_, e = q.exec("insert into project_environment_set_variables(id,environment_set_id,key,value_text,credential_id,is_secret,description,created_at,updated_at) values(?,?,?,?,?,?,?,?,?)", vid, id, key, value, reference, flag(secret), desc, created, updated)
		if e != nil {
			return e
		}
	}
	return nil
}
