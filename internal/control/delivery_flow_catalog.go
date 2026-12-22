package control

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/google/uuid"
)

func catalogProjects(query url.Values) ([]string, error) {
	var ids []string
	switch {
	case query.Has("projectIds"):
		if query.Has("projectId") || len(query["projectIds"]) != 1 {
			return nil, reject(400, "请使用一种项目筛选方式")
		}
		ids = strings.Split(query.Get("projectIds"), ",")
	case query.Has("projectId"):
		if len(query["projectId"]) != 1 {
			return nil, reject(400, "请使用一种项目筛选方式")
		}
		ids = []string{query.Get("projectId")}
	default:
		return nil, nil
	}
	if len(ids) > 50 {
		return nil, reject(400, "请选择 1 至 50 个有效项目")
	}
	selected := []string{}
	for _, id := range ids {
		parsed, err := uuid.Parse(id)
		if err != nil || len(id) != 36 {
			return nil, reject(400, "请选择 1 至 50 个有效项目")
		}
		if !slices.Contains(selected, parsed.String()) {
			selected = append(selected, parsed.String())
		}
	}
	return selected, nil
}

type catalogFlowKey struct {
	Project string `json:"project"`
	Flow    string `json:"flow"`
}

func (q *request) deliveryFlowCatalog() (any, error) {
	selected, err := catalogProjects(q.URL.Query())
	if err != nil {
		return nil, err
	}
	query := `select p.id,p.name,g.draft_json,g.published_version,v.definition_json,v.retired_at,
   case when g.revision=v.source_revision then 0 else 1 end as changed
   from projects p join execution_graphs g on g.project_id=p.id
   left join execution_graph_versions v on v.graph_id=g.id and v.version=g.published_version
   where p.deleted_at is null and p.id<>? and not exists(select 1 from project_workspaces w where w.project_id=p.id and w.flows_enabled=0)`
	args := []any{systemProject}
	if selected != nil {
		query += " and p.id in (" + q.listParam() + ")"
		args = append(args, encode(selected))
	}
	projects, err := q.rows(query+" order by p.name,p.id", args...)
	if err != nil {
		return nil, err
	}
	result := []object{}
	ids := []string{}
	byFlow := map[catalogFlowKey]object{}
	for _, p := range projects {
		project := field(p, "id")
		flows, changed, err := summarizeCatalogGraph(p)
		if err != nil {
			return nil, err
		}
		for _, flow := range flows {
			byFlow[catalogFlowKey{project, field(flow, "id")}] = flow
		}
		ids = append(ids, project)
		result = append(result, object{"projectId": project, "projectName": p["name"], "hasDraftChanges": changed, "flows": flows})
	}
	if len(byFlow) == 0 {
		return result, nil
	}
	services, err := q.rows("select id,project_id,name from services where archived_at is null and project_id in ("+q.listParam()+")", encode(ids))
	if err != nil {
		return nil, err
	}
	names := map[[2]string]string{}
	for _, s := range services {
		names[[2]string{field(s, "project_id"), field(s, "id")}] = field(s, "name")
	}
	keys := make([]catalogFlowKey, 0, len(byFlow))
	for key, flow := range byFlow {
		keys = append(keys, key)
		flow["serviceIds"], flow["serviceNames"], flow["triggerKinds"] = []string{}, []string{}, []string{}
		id := field(flow, "serviceId")
		if name, ok := names[[2]string{key.Project, id}]; ok {
			flow["serviceIds"], flow["serviceNames"], flow["serviceName"] = []string{id}, []string{name}, name
		} else {
			delete(flow, "serviceId")
		}
	}
	triggers, err := q.rows("select project_id,flow_id,kind,config_json from execution_graph_triggers where enabled=1 and project_id in ("+q.listParam()+") order by created_at,id", encode(ids))
	if err != nil {
		return nil, err
	}
	for _, row := range triggers {
		flow := byFlow[catalogFlowKey{field(row, "project_id"), field(row, "flow_id")}]
		if flow == nil {
			continue
		}
		kind := field(row, "kind")
		if kind == "CRON" {
			var cfg struct {
				CronMode string `json:"cronMode"`
			}
			if err := json.Unmarshal([]byte(field(row, "config_json")), &cfg); err != nil {
				return nil, err
			}
			if cfg.CronMode == "POLL" {
				kind = "POLL"
			}
		}
		kinds := flow["triggerKinds"].([]string)
		if !slices.Contains(kinds, kind) {
			flow["triggerKinds"] = append(kinds, kind)
		}
	}
	// Fetch one indexed, top-level run per displayed flow.
	entries := `select json_extract(value,'$.project') as project,json_extract(value,'$.flow') as flow from json_each(?)`
	if q.api.Database.Dialect == "postgres" {
		entries = `select project,flow from json_to_recordset(cast(? as json)) as entry(project text,flow text)`
	}
	latest, err := q.rows(`select r.project_id,r.flow_id,r.id,r.status,r.created_at from (`+entries+`) wanted
  join execution_flow_runs r on r.id=(select run.id from execution_flow_runs run join execution_graph_versions v
  on v.graph_id=run.graph_id and v.version=run.version where run.project_id=wanted.project and run.flow_id=wanted.flow
  and run.parent_run_id is null and run.deleted_at is null and v.operation_plan_version_id is null
  order by run.created_at desc,run.id desc limit 1)`, encode(keys))
	if err != nil {
		return nil, err
	}
	for _, row := range latest {
		byFlow[catalogFlowKey{field(row, "project_id"), field(row, "flow_id")}]["latestRun"] = object{"id": row["id"], "status": row["status"], "createdAt": row["created_at"]}
	}
	return result, nil
}

func summarizeCatalogGraph(project object) ([]object, bool, error) {
	draft, err := unmarshalGraph(field(project, "draft_json"))
	if err != nil {
		return nil, false, err
	}
	var published object
	if doc := field(project, "definition_json"); doc != "" && project["retired_at"] == nil {
		published, err = unmarshalGraph(doc)
		if err != nil {
			return nil, false, err
		}
	}
	flows := []object{}
	indexes := map[string]int{}
	changed := project["changed"] != int64(0)
	hasDraftChanges := false
	if at(draft, "canvas", "model") == "FLOW_V2" {
		nodes := items(at(draft, "canvas", "nodes"))
		hasDraftChanges = (published == nil && len(nodes) > 0) || (published != nil && changed)
		for _, raw := range nodes {
			node := obj(raw)
			if field(node, "type") != "START" {
				continue
			}
			id := field(node, "id")
			indexes[id] = len(flows)
			flows = append(flows, object{"id": id, "name": node["name"], "serviceId": at(node, "start", "release", "serviceId"), "inDraft": true, "hasDraftChanges": true})
		}
	}
	if at(published, "canvas", "model") == "FLOW_V2" {
		for _, raw := range items(published["flows"]) {
			flow := obj(raw)
			if field(flow, "model") != "FLOW_V2" {
				continue
			}
			id := field(flow, "id")
			index, inDraft := indexes[id]
			entry := catalogRuntime(flow)
			entry["id"], entry["name"], entry["version"], entry["inDraft"], entry["hasDraftChanges"] = id, flow["name"], project["published_version"], inDraft, changed
			if inDraft {
				flows[index] = entry
			} else {
				flows = append(flows, entry)
			}
		}
	}
	return flows, hasDraftChanges, nil
}

func catalogRuntime(flow object) object {
	var start object
	var end string
	builds := map[string]bool{}
	var hasTask, checkout, blocksWorkspace, declaredArtifacts, unboundControl bool
	for _, raw := range items(flow["nodes"]) {
		node := obj(raw)
		declaredArtifacts = declaredArtifacts || at(node, "start", "artifacts") != nil || at(node, "finish", "artifacts") != nil
		switch field(node, "type") {
		case "START":
			start = obj(node["start"])
		case "END":
			end = field(node, "id")
		case "BUILD":
			builds[field(node, "id")] = true
			hasTask = true
		case "SHELL", "CHECK":
			hasTask = true
		case "CHECKOUT":
			checkout = true
		case "DEPLOY_ARTIFACT", "ROLLBACK_ARTIFACT", "SOURCE_REVIEW":
			blocksWorkspace = true
		case "CONDITION", "SWITCH":
			choice := obj(firstValue(node["condition"], node["branch"], node["switch"]))
			unboundControl = unboundControl || field(choice, "parameterKey") == ""
		}
	}
	buildEntry := len(builds) > 0 && start["workspaceRebuild"] == true
	for _, raw := range items(flow["edges"]) {
		edge := obj(raw)
		if builds[field(edge, "from")] && field(edge, "to") == end {
			buildEntry = true
		}
	}
	workspace := hasTask && !blocksWorkspace && (!declaredArtifacts || buildEntry)
	needsWorkspace := workspace && checkout && len(items(start["sources"])) == 0
	release := obj(start["release"])
	requiresArtifact := field(release, "artifactSource") == "RUN_PARAMETER"
	override := release["allowArtifactOverride"] == true
	runtimeInputs := requiresArtifact || override || needsWorkspace || unboundControl
	for _, raw := range items(start["variables"]) {
		variable := obj(raw)
		runtimeInputs = runtimeInputs || (variable["allowOverride"] == true && field(variable, "credentialId") == "")
	}
	return object{"allowedSources": graphdraft.EntrySources(flow), "serviceId": release["serviceId"], "needsArtifactInput": requiresArtifact || (override && release["useUpstreamArtifact"] == true),
		"supportsWorkspaceInput": workspace, "needsWorkspaceInput": needsWorkspace, "hasRuntimeInputs": runtimeInputs}
}
