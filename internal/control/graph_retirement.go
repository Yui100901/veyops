package control

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

func (q *request) retireGraphVersion() (any, error) {
	version, err := strconv.Atoi(chi.URLParam(q.Request, "version"))
	if err != nil || version < 1 {
		return nil, reject(400, "版本无效")
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	graph, err := q.graphRow()
	if err != nil {
		return nil, err
	}
	var id, definition string
	var retired sql.NullInt64
	err = q.row("select id,definition_json,retired_at from execution_graph_versions where graph_id=? and version=? and operation_plan_version_id is null", graph["id"], version).Scan(&id, &definition, &retired)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "执行图发布版本不存在")
	}
	if err != nil {
		return nil, err
	}
	if retired.Valid {
		return object{"version": version, "retiredAt": retired.Int64}, nil
	}
	if graph["publishedVersion"] == int64(version) {
		return nil, reject(409, "请先发布替代版本，再停用当前发布版本")
	}
	project := q.graphProject()
	var trigger string
	err = q.row("select name from execution_graph_triggers where project_id=? and version=? and enabled=1 order by id limit 1", project, version).Scan(&trigger)
	if err == nil {
		return nil, reject(409, "请先停用该版本的触发器「"+trigger+"」")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var pending bool
	err = q.row(`select exists(select 1 from execution_graph_trigger_events e join execution_graph_triggers t on t.id=e.trigger_id where t.project_id=? and e.graph_version=? and e.status='PENDING')`, project, version).Scan(&pending)
	if err != nil {
		return nil, err
	}
	if pending {
		return nil, reject(409, "该版本仍有已接收的触发事件，请等待派发完成")
	}
	def, err := unmarshalGraph(definition)
	if err != nil {
		return nil, err
	}
	paths, err := q.retiredCredentialPaths(project, id, def)
	if err != nil {
		return nil, err
	}
	stamp := now()
	if _, err = q.exec("update execution_graph_versions set retired_at=?,credential_paths_json=? where id=?", stamp, encode(paths), id); err != nil {
		return nil, err
	}
	err = q.audit("execution_graph.retire", "execution_graph", graph["id"], object{"projectId": project, "version": version})
	return object{"version": version, "retiredAt": stamp}, err
}

func (q *request) retiredCredentialPaths(project, versionID string, definition object) ([]object, error) {
	var authored referenceList
	authored.graph(src("GRAPH", "RUNNABLE", versionID), definition)
	refs, err := q.expandRefs(project, authored)
	if err != nil {
		return nil, err
	}
	ids := map[string][]string{}
	for _, r := range refs {
		kind := field(r, "resourceType")
		ids[kind] = append(ids[kind], field(r, "resourceId"))
	}
	type resource struct{ kind, id string }
	bindings := map[resource][]object{}
	for _, source := range []struct{ kind, query string }{
		{"SERVER", "select id,name,credential_id from servers where id"},
		{"REGISTRY", "select id,name,credential_id from registries where id"},
		{"REPOSITORY", "select id,name,credential_id from repositories where id"},
		{"ENVIRONMENT_SET", "select environment_set_id as id,key as name,credential_id from project_environment_set_variables where environment_set_id"},
	} {
		if len(ids[source.kind]) == 0 {
			continue
		}
		rows, err := q.rows(source.query+" in ("+q.listParam()+") and credential_id is not null order by id,name", encode(ids[source.kind]))
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			key := resource{source.kind, field(row, "id")}
			bindings[key] = append(bindings[key], row)
		}
	}
	out := []object{}
	for _, r := range refs {
		for _, binding := range bindings[resource{field(r, "resourceType"), field(r, "resourceId")}] {
			parts := []string{field(binding, "name")}
			for _, k := range []string{"viaGroupName", "viaTargetName", "nodeName", "fieldId"} {
				if s := field(r, k); s != "" {
					parts = append(parts, s)
				}
			}
			if r["viaGroupId"] != nil || r["viaTargetId"] != nil {
				parts = append(parts, "当时的候选目标")
			}
			path := object{"credentialId": binding["credential_id"], "path": strings.Join(parts, " → ")}
			for _, k := range []string{"flowId", "flowName", "nodeId"} {
				if r[k] != nil {
					path[k] = r[k]
				}
			}
			out = append(out, path)
		}
	}
	return out, nil
}
