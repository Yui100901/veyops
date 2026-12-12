package control

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

//go:embed operation_presets.json
var operationPresets []byte

func (a *API) SeedPlans(ctx context.Context) error {
	tx, e := a.Database.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	req, _ := http.NewRequestWithContext(ctx, "GET", "/", nil)
	q := &request{api: a, Request: req, tx: tx}
	var user string
	e = q.row("select id from users where role='ADMIN' and status='ACTIVE' order by created_at,id limit 1").Scan(&user)
	if errors.Is(e, sql.ErrNoRows) {
		return nil
	}
	if e != nil {
		return e
	}
	var presets []object
	if e = json.Unmarshal(operationPresets, &presets); e != nil {
		return e
	}
	t := now()
	for _, p := range presets {
		id := field(p, "id")
		delete(p, "id")
		if _, e = q.exec("insert into operation_plans(id,name,description,category,created_by,created_at,updated_at) values(?,?,?,?,?,?,?) on conflict(id) do nothing", id, p["name"], p["description"], p["category"], user, t, t); e != nil {
			return e
		}
		if _, e = q.exec("insert into operation_plan_versions(id,plan_id,version,schema_version,definition_json,created_by,created_at) values(?,?,1,2,?,?,?) on conflict(plan_id,version) do nothing", strings.Replace(id, "41000000", "42000000", 1), id, encode(p), user, t); e != nil {
			return e
		}
	}
	return tx.Commit()
}

const planCols = `p.id,p.name,p.description,p.category,p.current_version as "currentVersion",p.current_version as version,p.enabled,p.created_at as "createdAt"`

func (q *request) readPlans(id string) ([]object, error) {
	query := "select " + planCols + ",v.definition_json from operation_plans p left join operation_plan_versions v on v.plan_id=p.id and v.version=p.current_version where p.enabled=1 order by p.created_at desc,p.id"
	var args []any
	if id != "" {
		if e := q.planExists(id); e != nil {
			return nil, e
		}
		query = `select id,version,created_at as "createdAt",definition_json from operation_plan_versions where plan_id=? order by version desc`
		args = []any{id}
	}
	rows, e := q.rows(query, args...)
	if e != nil {
		return nil, e
	}
	for i, r := range rows {
		def, e := parseObject(r["definition_json"])
		if e != nil {
			return nil, e
		}
		if def == nil {
			def = object{"steps": []any{}}
		}
		v := presentPlan(def)
		delete(r, "definition_json")
		if en, ok := r["enabled"]; ok {
			r["enabled"] = en == int64(1)
		}
		maps.Copy(v, r)
		rows[i] = v
	}
	return rows, nil
}
func (q *request) planExists(id string) error {
	var exists bool
	if e := q.row("select exists(select 1 from operation_plans where id=?)", id).Scan(&exists); e != nil {
		return e
	}
	if !exists {
		return reject(404, "运维方案不存在")
	}
	return nil
}

func savePlan(q *request) (any, error) {
	d, e := q.planDefinition()
	if e != nil {
		return nil, e
	}
	return q.write(operator, false, func(q *request) (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		if p := field(d, "projectId"); p != "" {
			if e := q.project(p); e != nil {
				return nil, e
			}
		}
		id := chi.URLParam(q.Request, "id")
		action := "operation_plan.update"
		t := now()
		var added int64
		var version int
		if id == "" {
			id = uuid.NewString()
			action = "operation_plan.create"
			added = t
			version = 1
			_, e = q.exec("insert into operation_plans(id,name,description,category,created_by,created_at,updated_at) values(?,?,?,?,?,?,?)", id, d["name"], d["description"], d["category"], q.user.ID, t, t)
		} else {
			e = q.row("update operation_plans set current_version=current_version+1,name=?,description=?,category=?,updated_at=? where id=? and enabled=1 returning current_version,created_at", d["name"], d["description"], d["category"], t, id).Scan(&version, &added)
		}
		if errors.Is(e, sql.ErrNoRows) {
			return nil, reject(404, "运维方案不存在")
		}
		if e != nil {
			return nil, e
		}
		schema := 2
		if d["canvas"] != nil {
			schema = 3
		}
		if _, e = q.exec("insert into operation_plan_versions(id,plan_id,version,schema_version,definition_json,created_by,created_at) values(?,?,?,?,?,?,?)", uuid.NewString(), id, version, schema, encode(d), q.user.ID, t); e != nil {
			return nil, e
		}
		v := presentPlan(d)
		maps.Copy(v, object{"id": id, "currentVersion": version, "version": version, "enabled": true, "createdAt": added})
		return v, q.audit(action, "operation_plan", id, nil)
	})
}
func (a *API) operationPlans(r chi.Router) {
	a.route(r, "GET", "operation-plans", 200, signed, func(q *request) (any, error) { return q.readPlans("") })
	a.route(r, "GET", "operation-plans/{id}/versions", 200, signed, func(q *request) (any, error) { return q.readPlans(chi.URLParam(q.Request, "id")) })
	a.direct(r, "POST", "operation-plans/_compile", 201, operator, (*request).compileSharedPlan)
	a.direct(r, "POST", "operation-plans", 201, operator, savePlan)
	a.direct(r, "PATCH", "operation-plans/{id}", 200, operator, savePlan)
	a.route(r, "DELETE", "operation-plans/{id}", 200, operator, func(q *request) (any, error) {
		id := chi.URLParam(q.Request, "id")
		var found string
		e := q.row("update operation_plans set enabled=0,updated_at=? where id=? and enabled=1 returning id", now(), id).Scan(&found)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, reject(404, "运维方案不存在")
		}
		if e != nil {
			return nil, e
		}
		return object{"id": id}, q.audit("operation_plan.archive", "operation_plan", id, nil)
	})
	for _, action := range []string{"preview", "run"} {
		a.direct(r, "POST", "operation-plans/{id}/"+action, 201, operator, func(q *request) (any, error) { return q.runPlan(chi.URLParam(q.Request, "id"), action) })
	}
}
