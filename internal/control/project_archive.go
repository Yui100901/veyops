package control

import (
	"encoding/json"
	"fmt"
	"github.com/go-chi/chi/v5"
	"strings"
)

const activeRuns = "'QUEUED','RUNNING','WAITING','CANCEL_REQUESTED'"
const finishedTasks = "'SUCCESS','FAILED','PARTIAL_FAILED','CANCELLED','TIMED_OUT','NEEDS_ATTENTION'"

func (a *API) archiveProjectResources(r chi.Router) {
	for table, kind := range map[string]string{"services": "SERVICE", "repositories": "REPOSITORY"} {
		a.route(r, "DELETE", "projects/{project}/"+table+"/{resource}", 200, operator, func(q *request) (any, error) {
			project, id := chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "resource")
			if e := q.graphLock(); e != nil {
				return nil, e
			}
			if e := q.project(project); e != nil {
				return nil, e
			}
			col := "id"
			if kind == "REPOSITORY" {
				col += ",clone_url"
			}
			rs, e := q.rows("select "+col+" from "+table+" where id=? and project_id=? and archived_at is null", id, project)
			if e != nil {
				return nil, e
			}
			if len(rs) == 0 {
				return nil, reject(404, "项目资源不存在")
			}
			resource := projectResource{kind, id, field(rs[0], "clone_url")}
			refs, e := q.liveProjectUses(project, resource)
			if e != nil {
				return nil, e
			}
			if len(refs) > 0 {
				return nil, &problem{status: 409, message: "资源仍被「" + field(refs[0], "label") + "」引用，请先替换或停用对应配置、版本或任务计划。", references: refs}
			}
			if e = q.legacyProjectUse(project, resource); e != nil {
				return nil, e
			}
			t := now()
			if _, e = q.exec("update "+table+" set archived_at=?,updated_at=? where project_id=? and id=?", t, t, project, id); e != nil {
				return nil, e
			}
			return object{"success": true, "archived": true}, q.audit(strings.ToLower(kind)+".archive", "project", project, object{"resourceId": id})
		})
	}
}

func (q *request) legacyProjectUse(project string, r projectResource) error {
	query := "select v.definition_json from pipeline_versions v join pipelines p on p.id=v.pipeline_id where p.project_id=? and p.enabled=1 and p.id not like '________-____-8___-%'"
	args := []any{project}
	if r.kind == "SERVICE" {
		query += " and p.service_id=?"
		args = append(args, r.id)
	}
	rows, e := q.rows(query, args...)
	if e != nil {
		return e
	}
	conflict := reject(409, "资源被可运行的旧交付配置引用")
	for _, row := range rows {
		if r.kind == "SERVICE" {
			return conflict
		}
		var def object
		if e = json.Unmarshal([]byte(field(row, "definition_json")), &def); e != nil {
			return e
		}
		if def["repositoryId"] == r.id {
			return conflict
		}
		for _, n := range items(def["nodes"]) {
			if at(n, "type") == "CHECKOUT" && at(n, "repositoryId") == r.id {
				return conflict
			}
		}
	}
	return nil
}
func (q *request) liveProjectUses(project string, r projectResource) ([]object, error) {
	var refs []object
	add := func(kind, state string, row object) {
		if len(refs) == 20 {
			return
		}
		entry := object{"resourceType": r.kind, "resourceId": r.id, "projectId": project, "sourceKind": kind, "state": state}
		for _, k := range []string{"sourceId", "label", "version", "flowId", "flowName", "nodeId", "serviceId", "taskId", "runId", "triggerId"} {
			if row[k] != nil {
				entry[k] = row[k]
			}
		}
		refs = append(refs, entry)
	}
	if r.kind == "REPOSITORY" {
		links, e := q.rows(`select s.id as "serviceId",s.name as label from service_repositories l join services s on s.id=l.service_id where l.repository_id=? and s.project_id=? and s.archived_at is null order by s.id`, r.id, project)
		if e != nil {
			return nil, e
		}
		for _, l := range links {
			l["sourceId"] = field(l, "serviceId") + ":" + r.id
			add("SERVICE_REPOSITORY", "CONFIGURED", l)
		}
	}

	// Only load versions that can still be executed or are pinned by an active run.
	versions, e := q.rows(`select v.id as "sourceId",v.version,v.definition_json,v.retired_at,v.operation_plan_version_id,plan.enabled from execution_graph_versions v join execution_graphs g on g.id=v.graph_id left join operation_plan_versions ov on ov.id=v.operation_plan_version_id left join operation_plans plan on plan.id=ov.plan_id where g.project_id=? and (v.retired_at is null or exists(select 1 from execution_flow_runs run where run.graph_id=g.id and run.version=v.version and run.status in(`+activeRuns+`))) order by v.version desc`, project)
	if e != nil {
		return nil, e
	}
	byVersion := map[int64]map[string]object{}
	retired := map[int64]bool{}
	for _, v := range versions {
		var d object
		if e = json.Unmarshal([]byte(field(v, "definition_json")), &d); e != nil {
			return nil, e
		}
		version := v["version"].(int64)
		flows := graphFlows(d)
		byVersion[version] = flows
		retired[version] = v["retired_at"] != nil
		if retired[version] || v["operation_plan_version_id"] != nil && v["enabled"] != int64(1) {
			continue
		}
		for _, raw := range items(d["flows"]) {
			f := obj(raw)
			if r.flow(f, flows) {
				v["flowId"] = f["id"]
				v["flowName"] = f["name"]
				v["label"] = f["name"]
				add("GRAPH", "RUNNABLE", v)
			}
		}
	}
	triggers, e := q.rows(`select id as "sourceId",id as "triggerId",name as label,flow_id as "flowId",version,config_json from execution_graph_triggers where project_id=? and enabled=1 order by id`, project)
	if e != nil {
		return nil, e
	}
	for _, row := range triggers {
		n := row["version"].(int64)
		if byVersion[n] == nil || retired[n] {
			continue
		}
		var config object
		if e = json.Unmarshal([]byte(field(row, "config_json")), &config); e != nil {
			return nil, e
		}
		if r.trigger(field(row, "flowId"), byVersion[n], config) {
			add("TRIGGER", "RUNNABLE", row)
		}
	}
	runs, e := q.rows(`select id as "sourceId",id as "runId",version,flow_id as "flowId",flow_name as label,inputs_json from execution_flow_runs where project_id=? and status in(`+activeRuns+`) order by created_at desc,id`, project)
	if e != nil {
		return nil, e
	}
	for _, run := range runs {
		n := run["version"].(int64)
		var p object
		if e = json.Unmarshal([]byte(field(run, "inputs_json")), &p); e != nil {
			return nil, e
		}
		flow := field(run, "flowId")
		if r.run(p, flow, byVersion[n]) || r.called(flow, byVersion[n]) {
			add("RUN", "PENDING", run)
		}
	}
	tasks, e := q.rows(`select id as "sourceId",id as "taskId",name as label,service_id as "serviceId",payload_json from tasks where project_id=? and status not in(`+finishedTasks+`) order by created_at desc,id`, project)
	if e != nil {
		return nil, e
	}
	for _, task := range tasks {
		var p object
		if e = json.Unmarshal([]byte(field(task, "payload_json")), &p); e != nil {
			return nil, fmt.Errorf("invalid task reference snapshot: %w", e)
		}
		if r.matches("SERVICE", task["serviceId"]) || r.task(p) {
			add("TASK", "PENDING", task)
		}
	}
	return refs, nil
}
