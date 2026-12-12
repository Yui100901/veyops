package control

import (
	"database/sql"
	"errors"
	"reflect"
	"strconv"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/go-chi/chi/v5"
)

// Keep the legacy field endpoints usable for callers migrating independently
// of the editor. They never persist a draft or allocate a publication number.
func (a *API) graphFieldRoutes(r chi.Router) {
	a.direct(r, "POST", graphPrefix+"/_draft-fields", 201, operator, readSnapshot(operator, (*request).graphDraftFields))
	a.direct(r, "POST", graphPrefix+"/_publication-fields", 201, operator, readSnapshot(operator, (*request).graphCandidateFields))
	a.direct(r, "POST", graphPrefix+"/versions/{version}/_restore-fields", 201, operator, readSnapshot(operator, (*request).graphCandidateFields))
}

func nativeDraftCanvas(body object) (object, error) {
	def := obj(body["definition"])
	if def == nil {
		return nil, reject(400, "执行图定义无效")
	}
	canvas, err := graphdraft.DraftFields(def)
	if err != nil {
		return nil, graphIssue(err)
	}
	return canvas, nil
}

func (q *request) graphDraftFields() (any, error) {
	if _, err := q.graphRow(); err != nil {
		return nil, err
	}
	b, err := q.body("definition")
	if err != nil {
		return nil, err
	}
	return nativeDraftCanvas(b)
}

func (q *request) validateStoredProjectGraph() (any, error) {
	if _, err := q.graphRow(); err != nil {
		return nil, err
	}
	b, err := q.body("definition")
	if err != nil {
		return nil, err
	}
	def := obj(b["definition"])
	if def == nil {
		return nil, reject(400, "执行图定义无效")
	}
	// Enabled rules need the same binding checks as their publication
	// transaction. Delegate only these projects while a trigger owner exists.
	if q.api.SharedGraph != nil {
		var enabled bool
		if err := q.row("select exists(select 1 from execution_graph_triggers where project_id=? and enabled=1)", q.graphProject()).Scan(&enabled); err != nil {
			return nil, err
		}
		if enabled {
			return graphInvocation{q.raw}, nil
		}
	}
	return q.nativeGraphValidation(def)
}

func (q *request) revisionForGraphPreview() (object, error) {
	row, err := q.graphRow()
	if err != nil {
		return nil, err
	}
	body, err := q.body("expectedRevision")
	if err != nil {
		return nil, err
	}
	if err := checkGraphRevision(row, body); err != nil {
		return nil, err
	}
	return row, nil
}

func (q *request) graphCandidateFields() (any, error) {
	row, err := q.revisionForGraphPreview()
	if err != nil {
		return nil, err
	}
	version := 0
	if raw := chi.URLParam(q.Request, "version"); raw != "" {
		version, err = strconv.Atoi(raw)
		if err != nil || version < 1 {
			return nil, reject(400, "版本无效")
		}
	}
	def, err := q.nativeGraphCandidate(row, version, true)
	if err != nil {
		return nil, err
	}
	return object{"canvas": def["canvas"]}, nil
}

func (q *request) graphPublicationImpact() (any, error) {
	row, err := q.revisionForGraphPreview()
	if err != nil {
		return nil, err
	}
	next, err := q.nativeGraphCandidate(row, 0, false)
	if err != nil {
		return nil, err
	}
	var prior object
	version, _ := row["publishedVersion"].(int64)
	if version != 0 {
		var raw string
		err = q.row("select definition_json from execution_graph_versions where graph_id=? and version=? and operation_plan_version_id is null", row["id"], version).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(404, "项目执行图发布版本不存在")
		}
		if err != nil {
			return nil, err
		}
		prior, err = unmarshalGraph(raw)
		if err != nil {
			return nil, err
		}
	}
	rules, err := q.rows("select flow_id,name,config_json from execution_graph_triggers where project_id=? and enabled=1 order by name", q.graphProject())
	if err != nil {
		return nil, err
	}
	byFlow := map[string][]string{}
	for _, rule := range rules {
		config, err := parseObject(rule["config_json"])
		if err != nil {
			return nil, err
		}
		id, name := field(rule, "flow_id"), field(rule, "name")
		byFlow[id] = append(byFlow[id], name)
		if parent := field(config, "upstreamFlowId"); parent != "" && parent != id {
			byFlow[parent] = append(byFlow[parent], name)
		}
	}
	return object{"revision": row["revision"], "version": version + 1, "flows": changedGraphFlows(prior, next, byFlow)}, nil
}

// The editor displays current entries in canvas order, followed by removals
// in their original order. Positions and other canvas-only metadata do not
// participate in the flow comparison unless also present on projected nodes.
func changedGraphFlows(prior, next object, rules map[string][]string) []object {
	before, after := graphFlows(prior), graphFlows(next)
	changed := []object{}
	for _, definition := range []object{next, prior} {
		for _, raw := range items(definition["flows"]) {
			id := field(obj(raw), "id")
			if before[id] == nil && after[id] == nil {
				continue
			}
			old, current := before[id], after[id]
			delete(before, id)
			delete(after, id)
			if reflect.DeepEqual(old, current) {
				continue
			}
			name, change := field(current, "name"), "CHANGED"
			if old == nil {
				change = "ADDED"
			} else if current == nil {
				name, change = field(old, "name"), "REMOVED"
			}
			names := rules[id]
			if names == nil {
				names = []string{}
			}
			changed = append(changed, object{"id": id, "name": name, "change": change, "triggers": names})
		}
	}
	return changed
}
