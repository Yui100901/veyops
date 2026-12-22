package control

import (
	"maps"
	"slices"
	"strings"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

func (q *request) graphRunTargets(run string) (map[string][]object, error) {
	// An inspection belongs to a specific release target attempt. Never match
	// by server alone, or use a later audit event for a different action.
	rows, err := q.rows(`select t.task_id as "taskId",t.server_id as "serverId",t.server_name_snapshot as "serverName",
		t.status,t.exit_code as "exitCode",t.error_summary as "errorSummary",t.started_at as "startedAt",t.finished_at as "finishedAt",
		case when n.node_type in ('DEPLOY_ARTIFACT','ROLLBACK_ARTIFACT','HEALTH_CHECK') then (
			select a.details_json from audit_logs a
			where a.resource_type='execution-release-target' and a.resource_id=t.id and a.action='execution-flow.release.inspected'
			order by a.created_at desc,a.id desc limit 1
		) end as inspection_json
		from execution_node_runs n join task_targets t on t.task_id=n.task_id
		where n.run_id=? order by t.server_name_snapshot`, run)
	if err != nil {
		return nil, err
	}
	byTask := map[string][]object{}
	for _, target := range rows {
		observation, err := parseObject(target["inspection_json"])
		if err != nil {
			return nil, err
		}
		delete(target, "inspection_json")
		maps.Copy(target, selectFields(observation, "inspection"))
		if summary := field(target, "errorSummary"); summary != "" {
			target["errorSummary"] = redactLogText(summary, nil)
		}
		task := field(target, "taskId")
		byTask[task] = append(byTask[task], target)
	}
	return byTask, nil
}

func (q *request) graphRunNodes(run string, flows map[string]object, checkout object) ([]object, []object, error) {
	rows, err := q.rows(`select n.node_id as "nodeId",n.node_type as type,n.name,n.log,n.status,n.task_id as "taskId",
		n.child_run_id as "childRunId",coalesce(t.started_at,n.started_at) as "startedAt",n.finished_at as "finishedAt",
		n.output_json,n.evidence_json,n.dispatch_json,t.payload_json,t.status as task_status,t.available_at
		from execution_node_runs n left join tasks t on t.id=n.task_id where n.run_id=? order by n.position`, run)
	if err != nil {
		return nil, nil, err
	}
	targets, err := q.graphRunTargets(run)
	if err != nil {
		return nil, nil, err
	}
	nodes, deliveries := make([]object, 0, len(rows)), []object{}
	for _, row := range rows {
		evidence, err := parseObject(row["evidence_json"])
		if err != nil {
			return nil, nil, err
		}
		payload, err := parseObject(row["payload_json"])
		if err != nil {
			return nil, nil, err
		}
		dispatch, err := parseObject(row["dispatch_json"])
		if err != nil {
			return nil, nil, err
		}
		node := selectFields(row, "nodeId", "type", "name", "taskId", "childRunId", "startedAt", "finishedAt")
		node["log"] = redactLogText(field(row, "log"), nil)
		node["logSource"] = "NODE"
		if task := field(row, "taskId"); task != "" {
			node["logSource"] = "TASK"
			if list := targets[task]; len(list) > 0 {
				node["targets"] = list
			}
		}
		node["status"] = graphNodeStatus(row)
		if row["output_json"] != nil {
			output, err := parseObject(row["output_json"])
			if err != nil {
				return nil, nil, err
			}
			delete(output, "payloadHash")
			if reads := output["_reads"]; reads != nil {
				node["readEvidence"] = reads
				delete(output, "_reads")
			}
			if id := field(output, "alertId"); id != "" && (node["type"] == "OPEN_ALERT" || node["type"] == "RESOLVE_ALERT") {
				alert, e := q.runAlert(run, id)
				if e != nil {
					return nil, nil, e
				}
				node["alert"] = alert
			}
			node["output"] = output
		}
		maps.Copy(node, selectFields(evidence, "inputs", "environment", "outputFields", "issue", "snapshotTaskId"))
		if value, ok := checkout[field(node, "nodeId")]; ok {
			node["checkout"] = value
		}
		if sources := runVariableSources(payload, dispatch, field(node, "type")); sources != nil {
			node["variableSources"] = sources
		}
		if dispatch != nil {
			switch node["type"] {
			case "BUILD", "DEPLOY_ARTIFACT", "ROLLBACK_ARTIFACT":
				deliveries = append(deliveries, publicRunDelivery(dispatch, flows[field(dispatch, "flowId")]))
			}
		}
		nodes = append(nodes, node)
	}
	return nodes, deliveries, nil
}

func publicRunDelivery(plan, flow object) object {
	out := selectFields(plan, "nodeId", "flowId", "serviceId", "serviceUnscoped", "environmentId", "commitSha",
		"serverIds", "requireApproval", "requireCodeReview", "sourceReviews", "sourceReviewPendingMaterialization",
		"artifactIds", "artifactFromNodeId", "artifactFromField", "artifactFromParameterId", "artifactRefs",
		"artifactSkipped", "dependencySources", "sourceSnapshot", "rollbackBaseline", "composeTemplate")
	if plan["serviceUnscoped"] == true {
		out["serviceId"] = nil
	}
	if profile := obj(plan["profile"]); profile != nil {
		maps.Copy(out, selectFields(obj(profile["delivery"]), "method", "artifactPath", "composeSource"))
	} else {
		maps.Copy(out, selectFields(plan, "pipelineId", "pipelineVersion"))
	}
	if name, ok := flow["name"]; ok {
		out["flowName"] = name
	}
	setName := func(target object, key string, id any) {
		for _, n := range items(flow["nodes"]) {
			if id != nil && at(n, "id") == id && at(n, "name") != nil {
				target[key] = at(n, "name")
				return
			}
		}
	}
	setName(out, "nodeName", plan["nodeId"])
	setName(out, "artifactFromNodeName", plan["artifactFromNodeId"])
	if options := items(plan["alternatives"]); options != nil {
		possible := make([]object, 0, len(options))
		for _, option := range options {
			source := obj(option)
			candidate := selectFields(source, "commitSha", "artifactIds", "artifactRefs", "sourceSnapshot", "sourceReviews", "sourceReviewPendingMaterialization")
			if id, ok := source["artifactFromNodeId"]; ok {
				candidate["nodeId"] = id
				setName(candidate, "nodeName", id)
			}
			if id, ok := source["artifactFromField"]; ok {
				candidate["fieldId"] = id
			}
			possible = append(possible, candidate)
		}
		out["possibleArtifacts"] = possible
	}
	return out
}

// Prefer the actual task's variable provenance over the dispatch preview.
// Delivery layers override in file, configuration, node order, retaining the
// provenance of every preceding writer but never copying the variable values.
func runVariableSources(payload, dispatch object, kind string) []object {
	project := func(values []any) []object {
		if values == nil {
			return nil
		}
		out := make([]object, 0, len(values))
		for _, value := range values {
			out = append(out, selectFields(obj(value), "key", "source", "isSecret", "overriddenSources"))
		}
		return out
	}
	if actual := items(at(payload, "graphModule", "variableSources")); actual != nil {
		return project(actual)
	}
	if _, delivery := dispatch["pipelineId"]; !delivery {
		switch dispatch["type"] {
		case "SHELL", "CHECK":
			return project(items(dispatch["variableSources"]))
		case "LOAD_ENV":
			if kind == "LOAD_ENV" {
				return project(items(dispatch["variables"]))
			}
		}
		return nil
	}
	variables := map[string]object{}
	add := func(source object) {
		key := field(source, "key")
		if strings.HasPrefix(strings.ToUpper(key), "VEYOPS_") && source["source"] != "SYSTEM" {
			return
		}
		if previous := variables[key]; previous != nil {
			history := append(items(previous["overriddenSources"]), previous["source"])
			source["overriddenSources"] = append(history, items(source["overriddenSources"])...)
		}
		variables[key] = source
	}
	for _, item := range project(items(at(dispatch, "environmentFile", "variables"))) {
		add(item)
	}
	for _, value := range items(at(dispatch, "configuration", "variables")) {
		item := selectFields(obj(value), "key", "source", "overriddenSources")
		if sensitive, ok := obj(value)["sensitive"]; ok {
			item["isSecret"] = sensitive
		}
		add(item)
	}
	actual := firstValue(at(payload, "pipeline", "graph", "nodeEnvironmentSources"), at(dispatch, "buildEnvironment", "sources"))
	for _, item := range project(items(actual)) {
		add(item)
	}
	out := make([]object, 0, len(variables))
	for _, item := range variables {
		out = append(out, item)
	}
	order := collate.New(language.English)
	slices.SortFunc(out, func(a, b object) int { return order.CompareString(field(a, "key"), field(b, "key")) })
	return out
}
