package control

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func nativeOperations(t *testing.T, q *request, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object, host, cred string, preview object) {
	t.Helper()
	submit := object{"serverIds": []string{host}, "command": "pwd", "confirmed": true, "confirmationId": "native-command-fixture", "expectedTargetHash": preview["targetHash"]}
	wakes := 0
	q.api.WakeWorker = func() {
		wakes++
		var count int
		if err := q.row("select count(*) from tasks where idempotency_key like ?", "%:native-command-fixture").Scan(&count); err != nil || count != 1 {
			t.Fatalf("woke before committed task was visible: count=%d, err=%v", count, err)
		}
	}
	defer func() { q.api.WakeWorker = nil }()
	task := data(call("POST", "commands/execute", submit, 201))
	id := field(task, "id")
	if id == "" || data(call("POST", "commands/execute", submit, 201))["id"] != id {
		t.Fatal("command admission was not idempotent")
	}
	submit["command"] = "hostname"
	call("POST", "commands/execute", submit, 409)
	if wakes != 1 {
		t.Fatalf("one new submission woke worker %d times", wakes)
	}
	q.api.WakeWorker = nil
	var targets int
	if e := q.row("select count(*) from task_targets where task_id=?", id).Scan(&targets); e != nil || targets != 1 {
		t.Fatal("duplicated ledger", targets, e)
	}
	if data(call("GET", "tasks/"+id+"/command-reuse", nil, 200))["command"] != "pwd" {
		t.Fatal("command reuse lost")
	}
	list := call("GET", "credentials/usage-summary", nil, 200)
	if !strings.Contains(list.Body.String(), cred) {
		t.Fatal("missing credential summary")
	}
	uses := data(call("GET", "credentials/"+cred+"/usage", nil, 200))
	if !strings.Contains(encode(uses), host) || !strings.Contains(encode(uses), id) {
		t.Fatal("missing server or pending task", uses)
	}
	call("GET", "credentials/"+cred+"/usage?history=true", nil, 200)
	srv := data(call("GET", "servers/"+host, nil, 200))
	if !strings.Contains(encode(srv["recentCommands"]), id) {
		t.Fatal("missing submitted task")
	}
	group := data(call("POST", "server-groups", object{"name": "checked group", "description": "", "serverIds": []string{host}}, 201))
	g := "server-groups/" + field(group, "id")
	if !strings.Contains(encode(data(call("GET", g, nil, 200))["serverIds"]), host) {
		t.Fatal("missing host in group")
	}
	resources := data(call("POST", "projects", object{"name": "resource-index", "slug": "resource-index", "services": []object{{"name": "web", "slug": "web"}}}, 201))
	pid := field(resources, "id")
	gid := field(group, "id")
	vid := uuid.NewString()
	flow := object{"id": "entry", "name": "resource-check", "model": "FLOW_V2", "nodes": []object{{"id": "entry", "type": "START", "name": "使用组", "start": object{"execution": object{"groupId": gid}, "variables": []object{{"key": "ACCESS", "credentialId": cred}}}}}}
	if _, e := q.exec("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) select ?,id,1,1,?,0,created_by from projects where id=?", vid, encode(object{"flows": []object{flow}}), pid); e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{g + "/project-references", "servers/" + host + "/project-references"} {
		if !strings.Contains(call("GET", path, nil, 200).Body.String(), vid) {
			t.Fatal("lost published reference", path)
		}
	}
	if !strings.Contains(call("GET", "credentials/"+cred+"/usage", nil, 200).Body.String(), vid) {
		t.Fatal("missing credential flow")
	}
	call("DELETE", g, nil, 409)
	if _, e := q.exec("update execution_graph_versions set retired_at=1 where id=?", vid); e != nil {
		t.Fatal(e)
	}
	call("DELETE", g, nil, 200)
	call("GET", g, nil, 404)
	call("DELETE", "credentials/"+cred, nil, 409)
	if e := q.api.SeedPlans(q.Context()); e != nil {
		t.Fatal(e)
	}
	if e := q.api.SeedPlans(q.Context()); e != nil {
		t.Fatal(e)
	}
	plan := object{"name": "fixture", "steps": []object{{"name": "run", "command": "pwd"}}}
	created := data(call("POST", "operation-plans", plan, 201))
	url := "operation-plans/" + field(created, "id")
	review := object{"confirmed": true, "serverIds": []string{host}, "version": 1, "expectedTargetHash": preview["targetHash"]}
	pre := data(call("POST", url+"/preview", review, 201))
	review["expectedPlanRevision"] = pre["planRevision"]
	if pre["targetHash"] != preview["targetHash"] || !targetDigest.MatchString(field(pre, "configurationHash")) {
		t.Fatal("plan preview omitted its resolved inputs", pre)
	}
	review["expectedConfigurationHash"] = pre["configurationHash"]
	review["idempotencyKey"] = "plan-confirmation-fixture"
	review["timeout"] = 307
	call("POST", url+"/run", review, 409)
	delete(review, "timeout")
	checkScheduling(t, q, strings.TrimPrefix(url, "operation-plans/"), pid, host, preview, call, data)
	run := data(call("POST", url+"/run", review, 201))
	taskID := field(run, "id")
	if _, e := q.exec("update tasks set status='RUNNING' where id=?", taskID); e != nil {
		t.Fatal(e)
	}
	plan["steps"] = []object{{"name": "changed", "command": "hostname"}}
	call("PATCH", url, plan, 200)
	var snapshot string
	if e := q.row("select payload_json from tasks where id=? and operation_plan_version_id=?", taskID, run["operationPlanVersionId"]).Scan(&snapshot); e != nil || !strings.Contains(snapshot, "pwd") || strings.Contains(snapshot, "hostname") {
		t.Fatal("mutated submitted version", e)
	}
	if data(call("POST", url+"/run", review, 201))["id"] != taskID {
		t.Fatal("lost confirmation admitted a second run")
	}
	review["timeout"] = 307
	call("POST", url+"/run", review, 409)
	delete(review, "timeout")
	review["idempotencyKey"] = "different-confirmation-fixture"
	call("POST", url+"/run", review, 409)
	call("GET", url+"/versions", nil, 200)
	call("GET", "operation-plans", nil, 200)
	call("DELETE", url, nil, 200)
	call("POST", url+"/run", review, 400)
}
