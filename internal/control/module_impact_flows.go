package control

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/flowsteps"
	"github.com/Yui100901/veyops/internal/modules"
)

func (x *impactIndex) touchesNode(project string, n object) bool {
	step, _ := flowsteps.Resolve(n, nil)
	if slices.ContainsFunc(step.Modules, x.affects) || x.roles[[2]string{project, sceneRoleID(n)}] {
		return true
	}
	for _, key := range []string{"resourceAction", "resourceQuery", "iteration"} {
		cfg := obj(n[key])
		if x.has("GRANT", field(cfg, "grantId")) || x.has("NODE", field(obj(cfg["target"]), "nodeId")) || x.has("GROUP", field(obj(cfg["target"]), "groupId")) {
			return true
		}
	}
	return x.has("OPERATION", field(obj(n["operationCall"]), "operationId"))
}

func (x *impactIndex) graphs() {
	// Include all still-selectable versions. An older published version may be
	// pinned by a trigger, a project operation or an in-flight run.
	defs := map[flowKey]object{}
	for _, r := range x.list(`select g.project_id,v.version,v.definition_json from execution_graph_versions v
 join execution_graphs g on g.id=v.graph_id join projects p on g.project_id=p.id
 where v.retired_at is null and p.deleted_at is null and v.operation_plan_version_id is null`) {
		def, e := unmarshalGraph(field(r, "definition_json"))
		if e != nil {
			x.err = e
			return
		}
		for _, v := range items(def["flows"]) {
			flow := obj(v)
			defs[flowKey{field(r, "project_id"), field(flow, "id"), r["version"].(int64)}] = flow
		}
	}
	var ops []projectOperation
	for _, r := range x.list("select contract_json from project_operations") {
		var op projectOperation
		if e := json.Unmarshal([]byte(field(r, "contract_json")), &op); e != nil {
			x.err = e
			return
		}
		ops = append(ops, op)
	}
	// Follow cross-project operation calls to a fixed point, including callers
	// registered before their providers. Visited keys also bound bad cycles.
	for changed := true; changed; {
		changed = false
		for k, f := range defs {
			if x.flows[k] {
				continue
			}
			matched := x.affects("flows") || x.affects("servers") && flowsteps.Needs(f).Server
			for _, v := range items(f["nodes"]) {
				if x.touchesNode(k.project, obj(v)) {
					matched = true
					break
				}
			}
			if matched {
				x.flows[k] = true
				x.include("FLOW", object{"id": k.id, "name": f["name"], "project_id": k.project, "version": k.version, "hash": selectionHash(f)})
				changed = true
			}
		}
		for _, op := range ops {
			if x.has("OPERATION", op.ID) || !x.affects("flows") && !x.flows[flowKey{op.Project, op.Flow, op.Version}] {
				continue
			}
			x.include("OPERATION", object{"id": op.ID, "name": op.Name, "project_id": op.Project, "revision": op.Revision, "version": op.Version, "status": activeState(op.Enabled)})
			changed = true
		}
	}
	for _, r := range x.list(`select g.id,g.project_id,g.revision,g.draft_json,p.name from execution_graphs g join projects p on p.id=g.project_id where p.deleted_at is null`) {
		d, e := unmarshalGraph(field(r, "draft_json"))
		if e != nil {
			x.err = e
			return
		}
		for _, v := range items(at(d, "canvas", "nodes")) {
			if x.affects("flows") || x.touchesNode(field(r, "project_id"), obj(v)) {
				x.include("DRAFT", r)
				break
			}
		}
	}
}
func activeState(on bool) string {
	if on {
		return "ENABLED"
	}
	return "PAUSED"
}
func (x *impactIndex) automation() {
	for _, r := range x.list("select id,project_id,grant_id,revision,field_key as name,enabled from property_rules") {
		if x.has("GRANT", field(r, "grant_id")) || x.affects("events") || x.affects("telemetry") || x.affects("projects") {
			r["status"] = activeState(r["enabled"] == int64(1))
			x.include("PROPERTY_RULE", r)
		}
	}
	sources := map[string]bool{}
	for _, r := range x.list("select consumer_id,source_kind,source_id from resource_event_targets") {
		if x.references(field(r, "source_kind"), field(r, "source_id")) {
			sources[field(r, "consumer_id")] = true
		}
	}
	for _, r := range x.list("select id,project_id,grant_id,topic as name,revision,enabled,destination,settings_json from resource_event_consumers") {
		p := field(r, "project_id")
		matched := x.affects("events") || x.affects("projects") || x.has("GRANT", field(r, "grant_id")) || sources[field(r, "id")] || x.affects("notifications") && r["destination"] == "NOTICE"
		if r["destination"] == "FLOW" {
			var cfg flowEventBinding
			if e := json.Unmarshal([]byte(field(r, "settings_json")), &cfg); e != nil {
				x.err = e
				return
			}
			s := cfg.Spec
			matched = matched || x.affects("flows") || x.flows[flowKey{p, s.Entry, s.Version}] || x.roles[[2]string{p, s.Role}] || x.has("PROPERTY_RULE", s.Property) || x.affects("logs") && s.Origin == "LOG"
			r["name"] = s.Name
		}
		if matched {
			r["status"] = activeState(r["enabled"] == int64(1))
			x.include("SUBSCRIPTION", r)
		}
	}
	for _, r := range x.list("select id,project_id,name,version,flow_id,enabled,updated_at from execution_graph_triggers") {
		if x.affects("flows") || x.flows[flowKey{field(r, "project_id"), field(r, "flow_id"), r["version"].(int64)}] {
			r["status"] = activeState(r["enabled"] == int64(1))
			x.include("TRIGGER", r)
		}
	}
	if x.affects("operations") {
		for _, r := range x.list("select id,name,revision,status from operation_schedules where status<>'DELETED'") {
			x.include("SCHEDULE", r)
		}
	}
	if x.affects("delivery") {
		for _, r := range x.list(`select c.service_id as id,s.name,c.revision,c.project_id,c.next_at from service_protection_configs c join services s on s.id=c.service_id`) {
			r["status"] = activeState(r["next_at"] != nil)
			x.include("PROTECTION", r)
		}
	}
	if x.affects("ai") {
		for _, r := range x.list("select p.id,p.name,p.enabled,c.status,c.nonce from ai_providers p left join credentials c on c.id=p.credential_id") {
			x.include("MODEL", r)
		}
	}
}

const liveModuleRuns = `'QUEUED','WAITING','RUNNING','CANCEL_REQUESTED','WAITING_APPROVAL'`
const liveModuleTasks = `'PENDING','RUNNING','CANCEL_REQUESTED'`
const inFlightTargets = `'DISPATCHING','ACCEPTED'`

func (x *impactIndex) work() {
	runs := x.list(`select r.id,r.project_id,r.flow_id,r.flow_name as name,r.version,r.status,r.parent_run_id,r.execution_server_id,r.operation_schedule_run_id,
 c.parent_run_id as operation_parent from execution_flow_runs r left join project_operation_calls c on c.run_id=r.id
 where r.deleted_at is null and r.status in (` + liveModuleRuns + `)`)
	for changed := true; changed; {
		changed = false
		for _, r := range runs {
			if x.has("RUN", field(r, "id")) {
				continue
			}
			if x.affects("flows") || x.flows[flowKey{field(r, "project_id"), field(r, "flow_id"), r["version"].(int64)}] || x.has("RUN", field(r, "parent_run_id")) || x.has("RUN", field(r, "operation_parent")) ||
				x.affects("servers") && r["execution_server_id"] != nil || x.affects("operations") && r["operation_schedule_run_id"] != nil {
				x.include("RUN", r)
				changed = true
			}
		}
	}
	linked := map[string]bool{}
	if x.affects("actions") {
		marker := "json_type(payload_json,'$.nodeSource')='object'"
		if x.api.Database.Dialect == "postgres" {
			marker = "jsonb_typeof(payload_json::jsonb->'nodeSource')='object'"
		}
		for _, r := range x.list("select id from tasks where task_type='COMMAND' and status in (" + liveModuleTasks + ") and " + marker) {
			linked[field(r, "id")] = true
		}
	}
	for _, r := range x.list(`select n.task_id,n.run_id from execution_node_runs n join tasks t on n.task_id=t.id where t.status in (` + liveModuleTasks + `)`) {
		if x.has("RUN", field(r, "run_id")) {
			linked[field(r, "task_id")] = true
		}
	}
	for _, r := range x.list(`select d.task_id,d.operation_id,d.status,o.protocol,o.receipt_protocol from node_action_targets d join node_operation_routes o on o.operation_id=d.operation_id
 where d.status in ('PENDING','DISPATCHING','ACCEPTED')`) {
		if x.affects(strings.ToLower(field(r, "protocol"))) || x.affects(strings.ToLower(field(r, "receipt_protocol"))) || x.affects("https") && r["protocol"] == "GATEWAY" {
			linked[field(r, "task_id")] = true
		}
	}
	for _, r := range x.list(`select t.id,t.name,t.project_id,t.task_type,t.status,t.origin,t.idempotency_key,
 (select count(*) from node_action_targets d where d.task_id=t.id and d.status in (` + inFlightTargets + `)) as waiting
 from tasks t where t.deleted_at is null and t.status in (` + liveModuleTasks + `)`) {
		if linked[field(r, "id")] || x.affects(modules.Owner("task", field(r, "task_type"))) || x.affects("ai") && strings.HasPrefix(field(r, "idempotency_key"), "ai-") || x.affects("flows") && r["origin"] == "FLOW" {
			x.include("TASK", r)
		}
	}
}
