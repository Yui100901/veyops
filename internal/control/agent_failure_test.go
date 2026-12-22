package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestAgentFailureHandling(t *testing.T) {
	controlDatabases(t, testAgentFailureHandling)
}

func testAgentFailureHandling(t *testing.T, driver, location string) {
	db, err := store.Open(t.Context(), driver, location, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api := New(db, false)
	api.Register(router, map[string]bool{"agent-policies": true}, "test")
	q := &request{Request: httptest.NewRequest("GET", "/", nil), api: api}
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	scalar := func(query string, args ...any) string {
		t.Helper()
		var value string
		if err := q.row(query, args...).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	token := strings.Repeat("b", 64)
	call := func(method, path string, body object, status int) object {
		t.Helper()
		req := httptest.NewRequest(method, prefix+path, strings.NewReader(encode(body)))
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if status != w.Code {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "private-nonce") || strings.Contains(w.Body.String(), "private-host") {
			t.Fatal("raw SSH snapshot disclosed")
		}
		var out struct{ Data object }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Data
	}
	project, service, environment := uuid.NewString(), uuid.NewString(), uuid.NewString()
	actor, other := uuid.NewString(), uuid.NewString()
	put("insert into users(id,username,password_hash,role,created_at,updated_at) values(?,'user','x','ADMIN',0,0),(?,'other','x','OPERATOR',0,0)", actor, other)
	put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s',?,?,?,0)", actor, tokenHash(token), now()+600000)
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'p','p',?,0,0)", project, actor)
	put("insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'svc','svc',0,0)", service, project)
	put("insert into environments(id,project_id,name,slug,created_at,updated_at) values(?,?,'env','env',0,0)", environment, project)
	path := "ai/services/" + service + "/environments/" + environment + "/failure-handling"
	config := object{"enabled": true, "component": "node"}
	if got := call("GET", path, nil, 200); got["enabled"] != false || got["component"] != nil || encode(got["incidents"]) != "[]" {
		t.Fatal(got)
	}
	call("GET", strings.Replace(path, service, "bad", 1), nil, 400)
	call("GET", path+"?taskId=", nil, 400)
	call("GET", path+"?taskId="+actor+"&taskId="+other, nil, 400)
	call("PATCH", strings.Replace(path, environment, uuid.NewString(), 1), config, 404)
	put("update projects set deleted_at=1")
	call("GET", path, nil, 404)
	put("update projects set deleted_at=null")
	for _, b := range []object{{}, {"enabled": 1}, {"enabled": true, "component": "unknown"}, {"enabled": true, "extra": 1}} {
		call("PATCH", path, b, 400)
	}
	put("update users set role='OPERATOR' where id=?", actor)
	call("PATCH", path, config, 403)
	put("update users set role='ADMIN' where id=?", actor)
	view := call("PATCH", path, config, 200)
	if view["enabled"] != true || view["component"] != "node" {
		t.Fatal(view)
	}
	const revisionQuery = "select revision from ai_failure_settings"
	revision := scalar(revisionQuery)
	host, cred, group := uuid.NewString(), uuid.NewString(), uuid.NewString()
	put("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'ssh','SSH_PASSWORD','x','private-nonce','x',?,0,0)", cred, actor)
	put("insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'original','private-host','ops',?,'fp',0,0)", host, cred)
	put("insert into server_groups(id,name,created_at) values(?,'group',0)", group)
	put("insert into server_group_members(group_id,server_id,created_at) values(?,?,0)", group, host)
	put("insert into service_environment_configs(id,service_id,environment_id,target_selection_json,created_at,updated_at) values(?,?,?,?,0,0)", uuid.NewString(), service, environment, encode(object{"groupIds": []string{group}}))
	put("insert into operation_plans(id,name,created_by,created_at,updated_at) values(?,'node',?,0,0)", "41000000-0000-4000-8000-000000000003", actor)
	repo, checkout := uuid.NewString(), uuid.NewString()
	definition := object{"repositoryId": repo, "nodes": []object{{"type": "CHECKOUT", "repositoryId": checkout}}}
	payload := object{
		"pipeline": object{"projectId": project, "serviceId": service, "environmentId": environment, "definition": definition},
		"targets":  []sshTarget{{ID: host, Host: "private-host", Port: 22, Username: "ops", CredentialID: cred, Fingerprint: "fp", Nonce: "private-nonce"}},
	}
	task, proposal := uuid.NewString(), uuid.NewString()
	put("insert into ai_action_proposals(id,created_by,action_type,payload_json,preview_json,risk_level,expires_at,created_at) values(?,?,'initialize_component','{}','{}','HIGH',?,0)", proposal, actor, now()+600000)
	insert := func(id, status string, proposal any, at int) {
		t.Helper()
		put("insert into tasks(id,task_type,status,project_id,created_by,payload_json,created_at,updated_at) values(?,'PIPELINE','FAILED',?,?,?,0,0)", id, project, actor, encode(payload))
		put(`insert into ai_failure_incidents(task_id,service_id,environment_id,revision,status,summary,findings_json,proposal_id,created_at,updated_at)
			values(?,?,?,?,?,'summary','[{"code":"MISSING_TOOL"}]',?,?,1)`, id, service, environment, revision, status, proposal, at)
	}
	insert(task, "AWAITING_APPROVAL", proposal, 1)
	insert(uuid.NewString(), "PENDING", nil, 2)
	insert(uuid.NewString(), "DIAGNOSING", nil, 3)
	insert(uuid.NewString(), "REPAIRING", nil, 4)
	call("PATCH", path, config, 200)
	if scalar(revisionQuery) != revision {
		t.Fatal("repeated save changed revision")
	}
	filter := path + "?taskId=" + task
	approval := func(reject, approve bool) {
		t.Helper()
		list := items(call("GET", filter, nil, 200)["incidents"])
		if len(list) != 1 {
			t.Fatal(list)
		}
		row := obj(list[0])
		if row["canReject"] != reject || row["canApprove"] != approve || row["proposalId"] != proposal ||
			row["taskId"] != task || encode(row["findings"]) != `[{"code":"MISSING_TOOL"}]` {
			t.Fatal(row)
		}
	}
	approval(true, true)
	put("update users set role='VIEWER' where id=?", actor)
	approval(true, false)
	call("PATCH", path, config, 403)
	put("update users set role='ADMIN' where id=?", actor)
	put("update ai_action_proposals set created_by=?", other)
	approval(false, false)
	put("update ai_action_proposals set created_by=?,expires_at=0", actor)
	approval(false, false)
	put("update ai_action_proposals set expires_at=?", now()+600000)
	for _, policy := range []object{
		{"mode": "CONFIRM", "serverIds": []string{}},
		{"mode": "CONFIRM", "repositoryIds": []string{repo}},
		{"mode": "CONFIRM", "projectIds": []string{}},
		{"mode": "CONFIRM", "deniedActions": []string{"diagnose_deployment"}},
	} {
		call("PATCH", "ai/policies", policy, 200)
		if got := call("GET", path, nil, 200); encode(got["incidents"]) != "[]" || got["component"] != "node" {
			t.Fatal(got)
		}
	}
	call("PATCH", "ai/policies", object{"mode": "CONFIRM", "serverIds": []string{host}, "repositoryIds": []string{repo, checkout}}, 200)
	for _, policy := range []object{
		{"mode": "READ_ONLY", "projectId": project},
		{"mode": "CONFIRM", "projectId": project, "deniedActions": []string{"inspect_servers"}},
		{"mode": "CONFIRM", "projectId": project, "allowedActions": []string{}},
		{"mode": "CONFIRM", "projectId": project, "actionRules": []object{{"action": "initialize_component", "role": "ADMIN", "effect": "DENY"}}},
	} {
		call("PATCH", "ai/policies", policy, 200)
		approval(true, false)
	}
	call("DELETE", "ai/policies/projects/"+project, nil, 200)
	approval(true, true)
	for _, change := range [][2]string{
		{"update operation_plans set enabled=0", "update operation_plans set enabled=1"},
		{"update credentials set nonce='changed'", "update credentials set nonce='private-nonce'"},
		{"update servers set is_active=0", "update servers set is_active=1"},
		{"update servers set host_key_fingerprint='new'", "update servers set host_key_fingerprint='fp'"},
		{"update ai_failure_incidents set revision='stale'", "update ai_failure_incidents set revision=(select revision from ai_failure_settings)"},
	} {
		put(change[0])
		approval(true, false)
		put(change[1])
	}
	// A legacy projection would still see the original server in this mixed
	// group. The proposal must not allow approval against that partial list.
	sensor := uuid.NewString()
	put("insert into node_types(id,name,category_id) values('sensor','Sensor','iot')")
	put("insert into node_type_versions(type_id,version,state) values('sensor',1,'PUBLISHED')")
	put("insert into nodes(id,type_id,type_version,name,created_at,updated_at) values(?,'sensor',1,'Room sensor',0,0)", sensor)
	put("insert into node_group_members(group_id,node_id,created_at,sort_order) values(?,?,0,1)", group, sensor)
	approval(true, false)
	put("delete from node_group_members where group_id=? and node_id=?", group, sensor)
	extra := uuid.NewString()
	put("insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'extra','extra','ops',?,'fp',0,0)", extra, cred)
	put("insert into server_group_members(group_id,server_id,created_at) values(?,?,0)", group, extra)
	approval(true, false)
	legacy := uuid.NewString()
	put("insert into deployment_targets(id,name,created_at,updated_at) values(?,'legacy',0,0)", legacy)
	put("insert into deployment_target_servers(target_id,server_id) values(?,?)", legacy, host)
	put("update service_environment_configs set target_selection_json=null,target_id=?", legacy)
	approval(true, true)
	view = call("PATCH", path, object{"enabled": true, "component": nil}, 200)
	if view["component"] != nil || scalar(revisionQuery) == revision || scalar("select status from ai_action_proposals") != "EXPIRED" {
		t.Fatal(view)
	}
	rows := items(view["incidents"])
	if len(rows) != 4 || obj(rows[0])["status"] != "REPAIRING" {
		t.Fatal(rows)
	}
	for _, item := range rows[1:] {
		if obj(item)["status"] != "MANUAL" {
			t.Fatal(item)
		}
	}
	call("PATCH", path, object{"enabled": true}, 200)
	if scalar("select count(*) from audit_logs where user_id=? and action='ai.failure.manual'", actor) != "3" ||
		scalar("select count(*) from audit_logs where user_id=? and resource_id=? and action='ai.failure.configure'", actor, service) != "2" {
		t.Fatal("expected one audit for each change and stale incident")
	}
	for i := range 50 {
		insert(uuid.NewString(), "VERIFIED", nil, i+5)
	}
	if rows := items(call("GET", path, nil, 200)["incidents"]); len(rows) != 50 || obj(rows[49])["createdAt"] != float64(5) {
		t.Fatal("expected only the 50 most recent incidents")
	}
	approval(false, false)
}
