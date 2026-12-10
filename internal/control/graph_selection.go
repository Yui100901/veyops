package control

import (
	"context"
	"database/sql"
	"errors"
	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/go-chi/chi/v5"
	"slices"
	"time"
)

// Reconstruct the selected route from the requested publication. Compare the
// frozen server set against the runner's independently resolved selection.
func (q *request) selectedGraphFlow() (object, object, error) {
	id := chi.URLParam(q.Request, "flow")
	if !flowPath.MatchString(id) {
		return nil, nil, reject(400, "无效的执行流 ID")
	}
	row, e := q.graphRow()
	if e != nil {
		return nil, nil, e
	}
	body, e := q.body("version", "inputs")
	if e != nil {
		return nil, nil, e
	}
	ver, ok := body["version"].(float64)
	if !ok || ver < 1 || float64(int64(ver)) != ver {
		return nil, nil, reject(400, "版本无效")
	}
	var s string
	var retired sql.NullInt64
	e = q.row("select definition_json,retired_at from execution_graph_versions where graph_id=? and version=? and operation_plan_version_id is null", row["id"], int64(ver)).Scan(&s, &retired)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil, reject(404, "项目执行图发布版本不存在")
	}
	if e != nil {
		return nil, nil, e
	}
	if retired.Valid {
		return nil, nil, reject(409, "该执行图版本已停用")
	}
	def, e := unmarshalGraph(s)
	if e != nil {
		return nil, nil, e
	}
	if at(def, "canvas", "model") != "FLOW_V2" {
		return nil, body, nil
	}
	def, e = graphdraft.Compile(obj(def["canvas"]), true)
	if e != nil {
		return nil, nil, graphIssue(e)
	}
	for _, f := range items(def["flows"]) {
		if at(f, "id") == id {
			return obj(f), body, nil
		}
	}
	return nil, nil, reject(404, "执行流不存在")
}
func frozenServerIDs(flow, body object) []string {
	var values []any
	for _, n := range items(flow["nodes"]) {
		if at(n, "type") == "START" {
			values = items(at(n, "start", "execution", "serverIds"))
			if len(values) == 0 {
				if id, ok := at(n, "start", "execution", "serverId").(string); ok && id != "" {
					values = []any{id}
				}
			}
			break
		}
	}
	if len(values) == 0 {
		values = items(at(body, "inputs", "serverIds"))
	}
	ids := make([]string, 0, len(values))
	for _, v := range values {
		if id, ok := v.(string); ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}
func (a *API) graphValidationRoutes(r chi.Router) {
	a.direct(r, "POST", graphPrefix+"/validate", 201, operator, func(q *request) (any, error) {
		if _, e := q.graphRow(); e != nil {
			return nil, e
		}
		b, e := q.body("definition")
		if e != nil {
			return nil, e
		}
		// Preserve field- and resource-specific diagnostics from their owners.
		ctx, cancel := context.WithTimeout(q.Context(), 30*time.Second)
		defer cancel()
		result, e := q.graphCall(ctx, "validate", q.raw)
		if e != nil || len(items(result["issues"])) != 0 {
			return result, e
		}
		if _, e = graphdraft.Compile(obj(at(b, "definition", "canvas")), true); e != nil {
			return object{"issues": []any{e}}, nil
		}
		return result, nil
	})
	a.direct(r, "POST", graphPrefix+"/flows/{flow}/preview", 201, operator, func(q *request) (any, error) {
		if _, _, e := q.selectedGraphFlow(); e != nil {
			return nil, e
		}
		if q.api.SharedGraph == nil {
			return nil, reject(503, "执行图预览服务不可用")
		}
		return graphInvocation{q.raw}, nil
	})
}
