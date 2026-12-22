package control

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
)

// mode selects the current, historical, combined or removal view. Archived
// projects still contribute unfinished runs/tasks to deletion checks.
type referenceScope struct {
	project, mode string
	archived      bool
	historyLimit  int
}

func (s referenceScope) want(state string) bool {
	if s.archived && state != "HISTORY" && state != "PENDING" {
		return false
	}
	switch s.mode {
	case "runnable":
		return state == "RUNNABLE"
	case "history":
		return state == "HISTORY"
	case "current":
		return state != "HISTORY"
	case "remove":
		return state == "PENDING" || !s.archived && (state == "RUNNABLE" || state == "CONFIGURED")
	}
	return true
}
func src(kind, state string, id any) object {
	return object{"sourceKind": kind, "state": state, "sourceId": id}
}
func parseObject(v any) (object, error) {
	if v == nil {
		return nil, nil
	}
	s, ok := v.(string)
	if !ok {
		return nil, fmt.Errorf("invalid JSON column")
	}
	var o object
	e := json.Unmarshal([]byte(s), &o)
	return o, e
}
func (q *request) configuredRefs(sc referenceScope, l *referenceList) error {
	if !sc.want("HISTORY") && !sc.want("CONFIGURED") {
		return nil
	}
	state := func(row object) string {
		if sc.archived || row["archived"] != nil {
			return "HISTORY"
		}
		return "CONFIGURED"
	}
	// Columns are projected explicitly; variable values and credential material are never loaded.
	queries := []struct{ kind, sql string }{
		{"SERVICE_PROTECTION", "select s.id,s.id as svc,s.name as label,s.archived_at as archived,c.config_json from service_protection_configs c join services s on s.id=c.service_id and s.project_id=c.project_id where c.project_id=? order by s.id"},
		{"ENVIRONMENT_DEFAULT", "select id,name as label,id as env,archived_at as archived,updated_at as revision,default_target_selection_json as selection from environments where project_id=? and default_target_selection_json is not null order by id"},
		{"SERVICE_ENVIRONMENT", "select c.id,s.name || ' · ' || e.name as label,s.id as svc,e.id as env,coalesce(s.archived_at,e.archived_at) as archived,c.updated_at as revision,c.target_selection_json as selection,c.target_id,c.config_json from service_environment_configs c join services s on s.id=c.service_id join environments e on e.id=c.environment_id and e.project_id=s.project_id where s.project_id=? order by c.id"},
		{"SERVICE_REPOSITORY", "select s.id || ':' || r.id as id,s.id as svc,s.name as label,r.id as repo,coalesce(s.archived_at,r.archived_at) as archived from service_repositories l join services s on s.id=l.service_id join repositories r on r.id=l.repository_id and r.project_id=s.project_id where s.project_id=? order by s.id,r.id"},
		{"REPOSITORY", "select id,name as label,archived_at as archived,credential_id from repositories where project_id=? and credential_id is not null order by id"},
		{"VARIABLE", "select id,key as label,credential_id from project_variables where project_id=? and credential_id is not null order by id"},
		{"VARIABLE", "select v.id,v.key as label,v.credential_id,e.id as env,e.archived_at as archived from environment_variables v join environments e on e.id=v.environment_id where e.project_id=? and v.credential_id is not null order by v.id"},
		{"VARIABLE", "select v.id,v.key as label,v.credential_id,s.id as svc,e.id as env,coalesce(e.archived_at,s.archived_at) as archived from service_environment_variables v join services s on s.id=v.service_id join environments e on e.id=v.environment_id and s.project_id=e.project_id where s.project_id=? and v.credential_id is not null order by v.id"},
		{"VARIABLE", "select v.id,v.key as label,v.credential_id,e.archived_at as archived from project_environment_set_variables v join project_environment_sets e on e.id=v.environment_set_id where e.project_id=? and v.credential_id is not null order by v.id"},
	}
	for _, query := range queries {
		rows, e := q.rows(query.sql, sc.project)
		if e != nil {
			return e
		}
		for _, r := range rows {
			st := state(r)
			if !sc.want(st) {
				continue
			}
			s := withSource(src(query.kind, st, r["id"]), "serviceId", r["svc"], "environmentId", r["env"], "label", r["label"], "revision", r["revision"])
			l.add(s, "LEGACY_TARGET", r["target_id"])
			l.add(s, "REPOSITORY", r["repo"])
			l.add(s, "CREDENTIAL", r["credential_id"])
			sel, e := parseObject(r["selection"])
			if e != nil {
				return e
			}
			l.sel(s, sel)
			cfg, e := parseObject(r["config_json"])
			if e != nil {
				return e
			}
			if query.kind == "SERVICE_PROTECTION" {
				for _, endpoint := range []string{"source", "storage", "validation"} {
					l.add(s, "SERVER", at(cfg, endpoint, "target", "id"))
					l.add(s, "CREDENTIAL", at(cfg, endpoint, "target", "credentialId"))
					l.add(s, "CREDENTIAL", at(cfg, endpoint, "credentialId"))
				}
			} else {
				l.add(s, "REGISTRY", cfg["registryId"])
			}
		}
	}
	return nil
}
func (q *request) projectRefs(sc referenceScope) (referenceList, error) {
	var refs referenceList
	if e := q.configuredRefs(sc, &refs); e != nil {
		return nil, e
	}
	graph, err := q.graphAndRunRefs(sc)
	if err != nil {
		return nil, err
	}
	return q.expandRefs(sc.project, append(refs, graph...))
}

func (q *request) graphAndRunRefs(sc referenceScope) (referenceList, error) {
	var refs referenceList
	if sc.want("DRAFT") {
		rows, e := q.rows("select id,revision,draft_json from execution_graphs where project_id=?", sc.project)
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			d, e := parseObject(r["draft_json"])
			if e != nil {
				return nil, e
			}
			refs.graph(withSource(src("GRAPH", "DRAFT", r["id"]), "revision", r["revision"]), d)
		}
	}
	filter := ""
	if !sc.want("HISTORY") {
		filter = " and (v.retired_at is null or exists(select 1 from execution_flow_runs run where run.graph_id=g.id and run.version=v.version and run.status in(" + activeRuns + ")))"
	}
	rows, e := q.rows("select v.id,v.version,v.retired_at,v.operation_plan_version_id,p.enabled,v.definition_json from execution_graph_versions v join execution_graphs g on g.id=v.graph_id left join operation_plan_versions ov on ov.id=v.operation_plan_version_id left join operation_plans p on p.id=ov.plan_id where g.project_id=?"+filter+" order by v.version desc", sc.project)
	if e != nil {
		return nil, e
	}
	versions := map[int64]map[string]object{}
	live := map[int64]bool{}
	for _, r := range rows {
		n := r["version"].(int64)
		d, e := parseObject(r["definition_json"])
		if e != nil {
			return nil, e
		}
		versions[n] = graphFlows(d)
		live[n] = r["retired_at"] == nil
		state := "RUNNABLE"
		if sc.archived || !live[n] || r["operation_plan_version_id"] != nil && r["enabled"] != int64(1) {
			state = "HISTORY"
		}
		if sc.want(state) {
			refs.graph(withSource(src("GRAPH", state, r["id"]), "version", n), d)
		}
	}
	if sc.want("RUNNABLE") {
		rows, e = q.rows("select id,name,flow_id,version,config_json from execution_graph_triggers where project_id=? and enabled=1 order by id", sc.project)
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			n := r["version"].(int64)
			if !live[n] {
				continue
			}
			d, e := parseObject(r["config_json"])
			if e != nil {
				return nil, e
			}
			refs.triggerRefs(withSource(src("TRIGGER", "RUNNABLE", r["id"]), "version", n, "flowId", r["flow_id"], "label", r["name"]), d, versions[n])
		}
	}
	for _, state := range []string{"PENDING", "HISTORY"} {
		if !sc.want(state) {
			continue
		}
		runOp, taskOp, limit := "in", "not in", ""
		if state == "HISTORY" {
			runOp, taskOp, limit = "not in", "in", " limit "+strconv.Itoa(sc.historyLimit)
		}
		rows, e = q.rows("select id,flow_id,flow_name,version,inputs_json from execution_flow_runs where project_id=? and status "+runOp+"("+activeRuns+") order by created_at desc,id"+limit, sc.project)
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			f := versions[r["version"].(int64)]
			s := withSource(src("RUN", state, r["id"]), "version", r["version"], "runId", r["id"], "flowId", r["flow_id"], "label", r["flow_name"])
			d, e := parseObject(r["inputs_json"])
			if e != nil {
				return nil, e
			}
			refs.runRefs(s, d, f)
			if state == "PENDING" {
				for _, v := range selectedFlows(f, field(r, "flow_id")) {
					refs.flowRefs(s, v, f)
				}
			}
		}
		rows, e = q.rows("select id,name,service_id,environment_id,target_id,payload_json from tasks where project_id=? and status "+taskOp+"("+finishedTasks+") order by created_at desc,id"+limit, sc.project)
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			d, e := parseObject(r["payload_json"])
			if e != nil {
				return nil, e
			}
			s := withSource(src("TASK", state, r["id"]), "label", r["name"], "serviceId", r["service_id"], "environmentId", r["environment_id"], "taskId", r["id"], "runId", at(d, "pipeline", "graph", "runId"))
			refs.add(s, "LEGACY_TARGET", r["target_id"])
			refs.taskRefs(s, d)
		}
	}
	if sc.want("HISTORY") {
		rows, e = q.rows("select d.id,d.service_id,d.environment_id,d.server_id,r.task_id,x.server_name_snapshot,x.host_snapshot,x.port_snapshot from deployment_records d join pipeline_runs r on r.id=d.pipeline_run_id left join task_targets x on x.id=d.task_target_id where r.project_id=? and d.finished_at is not null order by d.started_at desc,d.id limit "+strconv.Itoa(sc.historyLimit), sc.project)
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			refs.add(withSource(src("DEPLOYMENT", "HISTORY", r["id"]), "taskId", r["task_id"], "serviceId", r["service_id"], "environmentId", r["environment_id"], "serverNameSnapshot", r["server_name_snapshot"], "hostSnapshot", r["host_snapshot"], "portSnapshot", r["port_snapshot"]), "SERVER", r["server_id"])
		}
		rows, e = q.rows("select id,service_id,server_id,registry_id,graph_run_id,artifact_name from artifacts where project_id=? order by created_at desc,id limit "+strconv.Itoa(sc.historyLimit), sc.project)
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			s := withSource(src("ARTIFACT", "HISTORY", r["id"]), "serviceId", r["service_id"], "runId", r["graph_run_id"], "label", r["artifact_name"])
			refs.add(s, "SERVER", r["server_id"])
			refs.add(s, "REGISTRY", r["registry_id"])
		}
	}
	return refs, nil
}

func (q *request) expandRefs(project string, refs referenceList) (referenceList, error) {
	// Expand only live authored memberships. Pending and historical snapshots carry their own hosts.
	for _, kind := range []string{"SERVER_GROUP", "LEGACY_TARGET"} {
		sources := map[string][]object{}
		for _, r := range refs {
			if r["resourceType"] == kind && slices.Contains([]string{"CONFIGURED", "DRAFT", "RUNNABLE"}, field(r, "state")) {
				id := field(r, "resourceId")
				sources[id] = append(sources[id], r)
			}
		}
		if len(sources) == 0 {
			continue
		}
		ids := slices.Sorted(maps.Keys(sources))
		if kind == "SERVER_GROUP" {
			groups, err := q.loadNodeGroups(ids)
			if err != nil {
				return nil, err
			}
			serverIDs := []string{}
			for _, g := range groups {
				if g.legacy() {
					serverIDs = append(serverIDs, g.NodeIDs...)
				}
			}
			bindings, err := q.effectiveNodeBindings(distinct(serverIDs))
			if err != nil {
				return nil, err
			}
			visited := map[string]bool{}
			for _, g := range groups {
				visited[g.ID] = true
				for _, source := range sources[g.ID] {
					if !g.legacy() || len(g.NodeIDs) == 0 {
						source["blockedReason"] = "分组为空或含非服务器节点，请在节点管理中调整成员"
						continue
					}
					for _, nodeID := range g.NodeIDs {
						if b, ok := findNodeBinding(bindings[nodeID], "server.exec", 1); !ok || !b.Ready {
							source["blockedReason"] = "组内存在暂停、命令能力关闭或 SSH 接入不可用的服务器"
							break
						}
					}
					for _, nodeID := range g.NodeIDs {
						refs = append(refs, withSource(source, "resourceType", "SERVER", "resourceId", nodeID, "viaGroupId", g.ID, "viaGroupName", g.Name))
					}
				}
			}
			for id, list := range sources {
				if !visited[id] {
					for _, source := range list {
						source["blockedReason"] = "原分组已失效，请重新选择"
					}
				}
			}
			continue
		}
		idKey, nameKey := "viaTargetId", "viaTargetName"
		rows, e := q.rows("select g.id,g.name,m.server_id from deployment_target_servers m join deployment_targets g on g.id=m.target_id where g.id in("+q.listParam()+") order by g.id,m.sort_order,m.server_id", encode(ids))
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			for _, s := range sources[field(r, "id")] {
				refs = append(refs, withSource(s, "resourceType", "SERVER", "resourceId", r["server_id"], idKey, r["id"], nameKey, r["name"]))
			}
		}
	}
	addresses := map[string][]string{}
	for _, r := range refs {
		if r["resourceType"] == "REPOSITORY" {
			if u, e := repoURL(field(r, "resourceId")); e == nil {
				addresses[u] = nil
			}
		}
	}
	if len(addresses) > 0 {
		rows, e := q.rows("select id,clone_url from repositories where project_id=? and archived_at is null and clone_url in("+q.listParam()+") order by id", project, encode(slices.Sorted(maps.Keys(addresses))))
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			u := field(r, "clone_url")
			addresses[u] = append(addresses[u], field(r, "id"))
		}
	}
	out := referenceList{}
	seen := map[string]bool{}
	add := func(r object) {
		v := []any{}
		for _, k := range []string{"resourceType", "resourceId", "state", "sourceKind", "sourceId", "flowId", "nodeId", "fieldId", "serviceId", "environmentId", "viaGroupId", "viaTargetId"} {
			v = append(v, r[k])
		}
		key := encode(v)
		if !seen[key] {
			seen[key] = true
			out = append(out, r)
		}
	}
	for _, r := range refs {
		if r["resourceType"] == "REPOSITORY" {
			if u, e := repoURL(field(r, "resourceId")); e == nil && len(addresses[u]) > 0 {
				for _, id := range addresses[u] {
					add(withSource(r, "resourceId", id))
				}
				continue
			}
		}
		add(r)
	}
	return out, nil
}
