package control

import (
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestReleaseProtection(t *testing.T) {
	controlDatabases(t, testReleaseProtection)
}

func testReleaseProtection(t *testing.T, driver, location string) {
	f := newRuleFixture(t, driver, location)
	router := chi.NewRouter()
	modules, err := Modules(strings.Join(availableModules, ","))
	if err != nil {
		t.Fatal(err)
	}
	f.q.api.Register(router, modules, "fixture")
	f.router = router
	call := func(method, path string, b object, status int) object {
		t.Helper()
		return ruleResponse(t, f.call(t, method, path, b, nil), status)
	}
	const environments = "access/environments"
	create := func(name, flow, server string) object {
		t.Helper()
		return call("PUT", environments, object{"name": name, "projectId": f.project, "flowIds": []string{flow}, "serverIds": []string{server}}, 200)
	}
	env := create("production", "start", f.server)
	id := field(env, "id")
	path := environments + "/" + id + "/protection"
	rule := f.post(t, "", object{"kind": "API", "name": "Hook", "flowId": "start", "version": 1, "enabled": true}, 201)
	invoke := "/" + field(rule, "id") + "/invoke"

	// Capture an otherwise valid manual preview and scheduled slot before
	// turning on the policy. Neither can bypass it once enabled.
	operation := call("POST", "operation-plans", object{"name": "fixture", "steps": []object{{"name": "check", "command": "pwd"}}}, 201)
	planPath := "operation-plans/" + field(operation, "id")
	selection := object{"confirmed": true, "serverIds": []string{f.server}, "version": 1}
	preview := call("POST", planPath+"/preview", selection, 201)
	selection["expectedTargetHash"] = preview["targetHash"]
	selection["expectedPlanRevision"] = preview["planRevision"]
	selection["expectedConfigurationHash"] = preview["configurationHash"]
	due, schedule := now(), uuid.NewString()
	config := object{"anchorAt": due - 1000, "requireConfirmation": false, "timing": object{"type": "ONCE", "runAt": due}, "target": object{"serverIds": []string{f.server}}}
	f.put(t, `insert into operation_schedules(id,name,owner_id,kind,source_id,source_version,config_json,approved_targets_json,status,next_run_at,created_at,updated_at)
		values(?,'op','u','OPERATION_PLAN',?,1,?,?,'ENABLED',?,0,0)`, schedule, operation["id"], encode(config), encode(object{"hash": preview["targetHash"], "ids": []string{f.server}}), due)

	// A policy can only name active operators or administrators with current
	// visibility of this environment, project and one of its servers.
	viewer, reviewer, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	f.put(t, `insert into users(id,username,password_hash,role,created_at,updated_at)
		values(?,'viewer','x','VIEWER',0,0),(?,'reviewer','x','OPERATOR',0,0)`, viewer, reviewer)
	f.put(t, "insert into servers(id,name,host,username,created_at,updated_at) values(?,'other','127.0.0.2','fixture',0,0)", other)
	policy := object{"enabled": true, "revision": "", "environmentRevision": env["revision"]}
	for _, ids := range [][]string{{viewer}, {uuid.NewString()}, {"u", "u"}} {
		policy["approverIds"] = ids
		call("PUT", path, policy, 400)
	}
	policy["approverIds"] = []string{reviewer}
	f.put(t, "update users set status='DISABLED' where id=?", reviewer)
	call("PUT", path, policy, 400)
	f.put(t, "update users set status='ACTIVE' where id=?", reviewer)
	visibility := resourceScope{Restricted: true, Revision: uuid.NewString(), ProjectIDs: []string{f.project}, EnvironmentIDs: []string{id}, ServerIDs: []string{other}}
	f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceUserPrefix+reviewer, encode(visibility))
	call("PUT", path, policy, 400)
	visibility.ServerIDs, visibility.CommandServerIDs = []string{f.server}, []string{f.server}
	f.put(t, "update system_settings set value_json=? where key=?", encode(visibility), resourceUserPrefix+reviewer)
	policy["environmentRevision"] = uuid.NewString()
	call("PUT", path, policy, 409)
	policy["environmentRevision"] = env["revision"]
	f.q.api.SharedGraph = &SharedPlanGraph{}
	call("PUT", path, policy, 409)
	f.q.api.SharedGraph = nil
	enabled := call("PUT", path, policy, 200)
	f.count(t, "audit_logs where action='access.protection.enable'", 1)

	// Editing the environment cannot silently change the boundary or add
	// new deploy targets. Overlap by either the host or the flow is enough.
	call("PUT", environments, env, 409)
	call("DELETE", environments+"/"+id+"?revision="+field(env, "revision"), nil, 409)
	for _, conflict := range []object{create("same-host", "second", f.server), create("same-flow", "start", other)} {
		call("PUT", environments+"/"+field(conflict, "id")+"/protection", object{"enabled": true, "revision": "", "environmentRevision": conflict["revision"], "approverIds": []string{"u"}}, 409)
	}

	// A pre-existing trigger should keep a durable rejection, with no tasks
	// or partial runs. A raw command cannot substitute for an approved run.
	rejected := f.post(t, invoke, object{"eventId": "protected"}, 202)
	if rejected["status"] != "REJECTED" || field(rejected, "runId") != "" {
		t.Fatal("expected protected trigger rejection", rejected)
	}
	f.count(t, "execution_graph_trigger_events where status='REJECTED'", 1)
	f.count(t, "execution_flow_runs", 0)
	call("POST", planPath+"/run", selection, 403)
	if err := f.q.api.AdvanceOperationSchedules(t.Context(), due); err != nil {
		t.Fatal(err)
	}
	f.count(t, "operation_schedule_runs where schedule_id=? and status='FAILED' and task_id is null and reason like '%受保护%'", 1, schedule)
	f.count(t, "operation_schedules where id=? and status='PAUSED'", 1, schedule)
	cmd := object{"name": "check", "confirmed": true, "command": "true", "serverIds": []string{f.server}}
	call("POST", "commands/execute", cmd, 403)
	adminToken := f.token
	f.token = randomHex(32)
	f.put(t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values(?,?,?,?,0)", uuid.NewString(), reviewer, tokenHash(f.token), now()+600000)
	call("GET", "access/protections", nil, 403)
	work := call("GET", "access/workspace", nil, 200)
	if findObject(items(work["environments"]), "id", id)["protected"] != true || encode(at(work, "scope", "commandServerIds")) != "[]" {
		t.Fatal("workspace offered a protected command", work)
	}
	call("POST", "commands/execute", cmd, 403)
	f.count(t, "tasks", 0)
	f.token = adminToken

	in := graphStart{project: f.project, flowID: "start"}
	plan := &controlRunPlan{server: other, snapshot: object{"resourceEnvironmentId": id}}
	if f.q.checkProductionBoundary(in, plan) == nil {
		t.Fatal("alternative host bypassed protected flow")
	}
	f.q.approvedEnvironment = id
	if f.q.checkProductionBoundary(in, plan) == nil {
		t.Fatal("approval transferred to an unrelated server")
	}
	plan.server = f.server
	in.triggerType = "API"
	if f.q.checkProductionBoundary(in, plan) == nil {
		t.Fatal("approval transferred to a trigger")
	}
	f.q.approvedEnvironment = ""

	policy["revision"] = enabled["revision"]
	updated := call("PUT", path, policy, 200)
	if enabled["revision"] == updated["revision"] {
		t.Fatal("policy revision unchanged")
	}
	policy["enabled"], policy["approverIds"] = false, []string{}
	call("PUT", path, policy, 409)
	policy["revision"] = updated["revision"]
	call("PUT", path, policy, 200)
	f.count(t, "audit_logs where action='access.protection.disable'", 1)
	if encode(call("GET", "access/protections", nil, 200)["items"]) != "[]" {
		t.Fatal("disabled protection still active")
	}
	call("POST", "commands/execute", cmd, 201)
	call("POST", planPath+"/run", selection, 201)
	if out := f.post(t, invoke, object{"eventId": "released"}, 202); out["status"] != "QUEUED" {
		t.Fatal("unprotected trigger still blocked", out)
	}
	f.count(t, "execution_flow_runs", 1)
}
