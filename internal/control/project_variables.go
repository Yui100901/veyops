package control

import (
	"database/sql"
	"errors"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
	"slices"
	"strings"
)

var projectVariableFields = []string{"id", "key", "value_text", "credential_id", "is_secret", "description", "created_at", "updated_at"}

func (q *request) projectVars(project string) ([]object, error) {
	return q.rows("select v.*,c.type from project_variables v left join credentials c on c.id=v.credential_id where v.project_id=? order by v.key", project)
}
func (q *request) variablesView(project string, rows []object) object {
	return q.scopeVariables(variableScope{Kind: "project", ID: project}, rows)
}
func (q *request) scopeVariables(scope variableScope, rows []object) object {
	sorted := slices.Clone(rows)
	order := collate.New(language.English)
	slices.SortFunc(sorted, func(a, b object) int { return order.CompareString(field(a, "key"), field(b, "key")) })
	entries := make([][]any, 0, len(rows))
	for _, r := range sorted {
		tuple := make([]any, 0, len(projectVariableFields))
		for _, k := range projectVariableFields {
			tuple = append(tuple, r[k])
		}
		entries = append(entries, tuple)
	}
	return object{"variables": publicVariables(rows), "revision": q.api.Vault.VariableRevision(jsJSON([]any{scope, entries}))}
}

func publicVariables(rows []object) []object {
	vars := make([]object, 0, len(rows))
	for _, r := range rows {
		v := object{"id": r["id"], "key": r["key"], "value": r["value_text"], "isSecret": r["is_secret"] == int64(1), "description": r["description"], "createdAt": r["created_at"], "updatedAt": r["updated_at"]}
		if v["isSecret"] == true {
			v["value"] = nil
		}
		if r["credential_id"] != nil && r["type"] != nil && r["type"] != "ENVIRONMENT_VARIABLE" {
			v["credentialId"] = r["credential_id"]
		}
		vars = append(vars, v)
	}
	return vars
}

func (a *API) projectVariables(r chi.Router) {
	const base = "projects/{project}/variables"
	a.route(r, "GET", base, 200, signed, func(q *request) (any, error) {
		project := chi.URLParam(q.Request, "project")
		if err := q.project(project); err != nil {
			return nil, err
		}
		rows, err := q.projectVars(project)
		if err != nil {
			return nil, err
		}
		return q.variablesView(project, rows), nil
	})
	a.route(r, "PUT", base, 200, operator, saveProjectVars)
	a.route(r, "POST", base+"/{key}/reveal", 201, admin, func(q *request) (any, error) {
		project, key := chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "key")
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		if err := q.project(project); err != nil {
			return nil, err
		}
		var enc secrets.Envelope
		err := q.row("select c.ciphertext,c.nonce,c.auth_tag from project_variables v join credentials c on c.id=v.credential_id where v.project_id=? and v.key=? and v.is_secret=1 and c.status='ACTIVE'", project, key).Scan(&enc.Ciphertext, &enc.Nonce, &enc.Tag)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(404, "敏感变量不存在")
		}
		if err != nil {
			return nil, err
		}
		value, err := q.openVariable(enc)
		if err != nil {
			return nil, err
		}
		return object{"value": value}, q.audit("project.variables.reveal", "project", project, object{"key": key})

	})
}
func saveProjectVars(q *request) (any, error) {
	project := chi.URLParam(q.Request, "project")
	o, e := q.body("variables", "expectedRevision")
	if e != nil {
		return nil, e
	}
	vars, ok := o["variables"].([]any)
	if !ok || len(vars) > 100 || len(field(o, "expectedRevision")) != 64 {
		return nil, reject(400, "变量或修订号无效")
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	if e = q.project(project); e != nil {
		return nil, e
	}
	rows, e := q.projectVars(project)
	if e != nil {
		return nil, e
	}
	if q.variablesView(project, rows)["revision"] != o["expectedRevision"] {
		return nil, reject(409, "此处变量已被其他操作更新，请重新加载最新变量后再修改。")
	}
	byKey := map[string]object{}
	for _, r := range rows {
		byKey[field(r, "key")] = r
	}
	if _, e = q.exec("delete from project_variables where project_id=?", project); e != nil {
		return nil, e
	}
	seen := map[string]bool{}
	ordered := make([]object, 0, len(vars))
	for _, item := range vars {
		v, ok := item.(map[string]any)
		key := field(v, "key")
		if !ok || !variableName.MatchString(key) || strings.HasPrefix(strings.ToUpper(key), "VEYOPS_") || seen[key] {
			return nil, reject(400, "变量名称重复、无效或由系统保留")
		}
		seen[key] = true
		for k := range v {
			if !slices.Contains([]string{"key", "value", "credentialId", "isSecret", "keepSecret", "description"}, k) {
				return nil, reject(400, "变量字段无效")
			}
		}
		row, e := q.prepareProjectVar(v, byKey[key])
		if e != nil {
			return nil, e
		}
		if _, e = q.exec("insert into project_variables(id,project_id,key,value_text,credential_id,is_secret,description,created_at,updated_at) values(?,?,?,?,?,?,?,?,?)", row["id"], project, key, row["value_text"], row["credential_id"], row["is_secret"], row["description"], row["created_at"], row["updated_at"]); e != nil {
			return nil, e
		}
		ordered = append(ordered, row)
	}
	return q.variablesView(project, ordered), q.audit("project.variables.update", "project", project, object{"count": len(vars)})
}
func (q *request) prepareProjectVar(v, old object) (object, error) {
	key := field(v, "key")
	value, hasValue := v["value"].(string)
	cid, hasCred := v["credentialId"].(string)
	keep, hasKeep := v["keepSecret"].(bool)
	secret, hasSecret := v["isSecret"].(bool)
	if !hasSecret {
		secret = hasCred || keep || !hasValue && old["is_secret"] == int64(1)
	}
	desc, hasDesc := v["description"].(string)
	if !hasDesc {
		desc = field(old, "description")
	}
	bad := reject(400, "变量 "+key+" 的值与敏感设置不匹配")
	if (!hasValue && v["value"] != nil) || (!hasCred && v["credentialId"] != nil) || (!hasKeep && v["keepSecret"] != nil) || (!hasSecret && v["isSecret"] != nil) || (!hasDesc && v["description"] != nil) || !validText(value, 0, 65536) || !validText(desc, 0, 1000) || strings.ContainsRune(value, 0) || hasValue && hasCred || keep && (hasCred || hasValue) || !secret && (!hasValue || hasCred || keep) || secret && value == "••••••••••••" {
		return nil, bad
	}
	var ref, plain, kind any
	t := now()
	if secret {
		switch {
		case hasCred:
			if _, err := uuid.Parse(cid); err != nil {
				return nil, bad
			}
			rs, e := q.rows("select type from credentials where id=? and status='ACTIVE' and type<>'ENVIRONMENT_VARIABLE'", cid)
			if e != nil {
				return nil, e
			}
			if len(rs) == 0 {
				return nil, bad
			}
			ref = cid
			kind = rs[0]["type"]
		case hasValue:
			env, e := q.api.Vault.Seal(map[string]string{"value": value})
			if e != nil {
				return nil, e
			}
			ref = uuid.NewString()
			kind = "ENVIRONMENT_VARIABLE"
			if _, e = q.exec("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,key_version,status,created_by,created_at,updated_at) values(?,?,'ENVIRONMENT_VARIABLE',?,?,?,'v1','ACTIVE',?,?,?)", ref, key, env.Ciphertext, env.Nonce, env.Tag, q.user.ID, t, t); e != nil {
				return nil, e
			}
		default:
			ref = old["credential_id"]
			kind = old["type"]
			if ref == nil {
				return nil, bad
			}
		}
	} else {
		plain = value
	}
	id, created, updated := old["id"], old["created_at"], old["updated_at"]
	if id == nil {
		id = uuid.NewString()
		created = t
	}
	if old == nil || ref != old["credential_id"] || plain != old["value_text"] || desc != old["description"] {
		updated = t
	}
	return object{"id": id, "key": key, "value_text": plain, "credential_id": ref, "is_secret": int64(flag(secret)), "type": kind, "description": desc, "created_at": created, "updated_at": updated}, nil
}
