package control

import (
	"encoding/json"
	"maps"

	"github.com/Yui100901/veyops/internal/flowsteps"

	"github.com/go-chi/chi/v5"
)

func (a *API) graphRunDetailRoutes(r chi.Router) {
	a.route(r, "GET", graphPrefix+"/runs/{run}", 200, signed, signedSnapshot((*request).readGraphRun))
}

func (q *request) readGraphRun() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	run, err := resourceParam(q, "run")
	if err != nil {
		return nil, err
	}
	return q.graphRunDetail(project, run)
}

func (q *request) graphRunDetail(project, run string) (object, error) {
	rows, err := q.rows("select "+graphRunColumns+`,
		r.inputs_json,r.execution_admitted_at,r.workspace_path,r.workspace_cleanup_after,r.workspace_cleaned_at,
		v.definition_json,p.plan_id,p.version as plan_version
		from execution_flow_runs r
		left join release_batch_members m on m.run_id=r.id
		left join execution_graph_versions v on v.graph_id=r.graph_id and v.version=r.version
		left join operation_plan_versions p on p.id=v.operation_plan_version_id
		where r.project_id=? and r.id=? and r.deleted_at is null
		and exists(select 1 from execution_node_runs n where n.run_id=r.id)`, project, run)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "执行记录不存在")
	}
	row := rows[0]
	if row["definition_json"] == nil {
		return nil, reject(404, "执行图发布版本不存在")
	}
	definition, err := parseObject(row["definition_json"])
	if err != nil {
		return nil, err
	}
	flows := graphFlows(definition)
	flow := flows[field(row, "flowId")]
	if flow == nil {
		return nil, reject(404, "此版本中没有该执行流")
	}
	snapshot, err := parseObject(row["inputs_json"])
	if err != nil {
		return nil, err
	}
	nodes, deliveries, err := q.graphRunNodes(run, flows, obj(snapshot["checkoutProvenance"]))
	if err != nil {
		return nil, err
	}
	result := object{}
	if len(deliveries) > 0 {
		maps.Copy(result, deliveries[0])
	}
	maps.Copy(result, selectFields(row, "id", "projectId", "graphId", "version", "batchId", "flowId", "flowName",
		"status", "parentRunId", "taskId", "createdAt", "finishedAt", "createdBy", "triggerType"))
	if fence := obj(snapshot["deploymentFence"]); fence != nil {
		outcome, err := q.deploymentResult(run, field(row, "status"), field(fence, "key"), field(fence, "verification"))
		if err != nil {
			return nil, err
		}
		result["deploymentResult"] = outcome
	}
	if err = q.entryEvidence(result, run, snapshot, row["execution_admitted_at"]); err != nil {
		return nil, err
	}
	if err = q.entryReceipt(result, snapshot, run); err != nil {
		return nil, err
	}
	result["startedAt"] = row["createdAt"]
	if row["plan_id"] != nil && row["plan_version"] != nil {
		result["operationPlan"] = object{"id": row["plan_id"], "version": row["plan_version"]}
	}
	for _, n := range nodes {
		if n["type"] == "CONFIRM" && n["status"] == "WAITING" {
			def := findObject(items(flow["nodes"]), "id", field(n, "nodeId"))
			n["canConfirm"] = !q.user.Restricted && flowsteps.CanConfirm(obj(def["confirmation"]), field(row, "createdBy"), q.user.ID, q.user.Role)
		}
	}
	result["definition"], result["nodes"], result["deliveries"] = flow, nodes, deliveries
	result["environmentSet"] = snapshot["environmentSet"]
	result["trigger"] = firstValue(snapshot["trigger"], object{"triggeredAt": row["createdAt"]})
	maps.Copy(result, selectFields(snapshot, "parameterSources", "runNumber", "operation"))
	result["inputs"] = publicRunInputs(flow, obj(snapshot["inputs"]))
	result["outputs"] = object{}
	for _, n := range items(flow["nodes"]) {
		if at(n, "type") == "END" {
			for _, node := range nodes {
				if node["nodeId"] == at(n, "id") && node["status"] == "SUCCESS" && node["output"] != nil {
					result["outputs"] = node["output"]
				}
			}
			break
		}
	}

	ids := []string{}
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, delivery := range deliveries {
		for _, id := range items(delivery["artifactIds"]) {
			if s, ok := id.(string); ok {
				add(s)
			}
		}
	}
	built, err := q.rows(`select a.id from execution_node_runs n
		join pipeline_runs p on p.task_id=n.task_id join artifacts a on a.pipeline_run_id=p.id
		where n.run_id=? and a.project_id=? order by a.id`, run, project)
	if err != nil {
		return nil, err
	}
	for _, artifact := range built {
		add(field(artifact, "id"))
	}
	if plan := obj(snapshot["simplified"]); plan != nil {
		artifacts, err := q.graphRunArtifacts(project, run)
		if err != nil {
			return nil, err
		}
		for _, artifact := range artifacts {
			add(field(artifact, "id"))
		}
		add(field(obj(plan["release"]), "artifactId"))
		if args := at(plan, "environment", "runtimeInputs"); args != nil {
			result["runtimeInputs"] = args
		}
		result["simplified"] = publicRunPlan(row, flow, plan, nodes, artifacts)
	}
	result["artifactIds"] = ids
	return result, nil
}

func publicRunInputs(flow, inputs object) object {
	out := selectFields(inputs, "targetId", "serverIds", "groupIds", "strategy", "maxParallel", "failurePolicy",
		"value", "environmentId", "commitSha", "artifactIds")
	parameters := object{}
	out["parameters"] = parameters
	for _, node := range items(flow["nodes"]) {
		if at(node, "type") != "START" {
			continue
		}
		for _, port := range items(at(node, "inputs")) {
			id := field(obj(port), "id")
			value, supplied := obj(inputs["parameters"])[id]
			if !supplied {
				continue
			}
			switch at(port, "type") {
			case "CREDENTIAL":
				parameters[id] = "[REDACTED]"
			case "VARIABLES":
				continue
			default:
				// Like publicParameters, omit values that cannot safely be
				// decoded after redaction instead of falling back to the raw input.
				var safe any
				if json.Unmarshal([]byte(redactLogText(encode(value), nil)), &safe) == nil {
					parameters[id] = safe
				}
			}
		}
		break
	}
	return out
}
