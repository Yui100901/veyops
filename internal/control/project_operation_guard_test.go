package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func (f *nodeFixture) reviewer() string {
	id := uuid.NewString()
	f.put(f.t, "insert into users(id,username,password_hash,role,created_at,updated_at) values(?,'reviewer','x','ADMIN',1,1)", id)
	f.put(f.t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at)values(?,?,?,?,1)", uuid.NewString(), id, tokenHash(tokenHash(id)), now()+600000)
	return id
}
func TestProjectOperationApproval(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		g := f.graph()
		g.publish(operationEntry("deploy", "FLOW_CALL", object{"execution": object{"serverId": f.server}}, false))
		reviewer := f.reviewer()
		env := releaseEnvironment{ID: uuid.NewString(), Name: "production", Revision: uuid.NewString(), ProjectID: f.project, FlowIDs: []string{"deploy"}, ServerIDs: []string{f.server}}
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceEnvironmentPrefix+env.ID, encode(env))
		p := releaseProtection{EnvironmentID: env.ID, Revision: uuid.NewString(), ApproverIDs: []string{reviewer}}
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", releaseProtectionPrefix+env.ID, encode(p))
		spec := testOperation("部署指定版本", "deploy", 2, "FLOW_CALL", operationCaller{Flow: "parent"})
		spec["environmentId"], spec["serverId"] = env.ID, f.server
		id := "op-" + uuid.NewString()
		f.setOp(id, 0, spec)
		g.publishNext(3, operationParent("parent", id, 1))
		actor := f.token
		f.token = tokenHash(reviewer)
		if items(f.api("GET", f.ops(), nil, 200))[0].(object)["canRun"] != false {
			t.Fatal("borrowed permission")
		}
		g.request("POST", "/flows/parent/preview", object{"version": 3}, 403)
		f.token = actor
		vote := object{"decision": "APPROVE", "comment": "已检查项目操作与版本"}
		start := func() (object, string) {
			t.Helper()
			r := g.callParent("parent", 3)
			approval := field(obj(opStep(r)["output"]), "approvalId")
			if approval == "" || r["status"] != "WAITING" || opStep(r)["childRunId"] != nil {
				t.Fatal(r)
			}
			path := "access/approvals/" + approval
			f.api("POST", path+"/decision", vote, 403)
			f.api("POST", path+"/execute", object{}, 409)
			f.token = tokenHash(reviewer)
			if !strings.Contains(encode(f.api("GET", "access/approvals", nil, 200)), field(r, "id")) {
				t.Fatal("missing parent binding")
			}
			f.api("POST", path+"/decision", vote, 200)
			f.api("POST", path+"/execute", object{}, 403)
			f.token = actor
			return r, path
		}
		stopped, stale := start()
		g.request("POST", "/runs/"+field(stopped, "id")+"/cancel", object{}, 201)
		f.api("POST", stale+"/execute", object{}, 409)
		f.count(t, "execution_flow_runs where flow_id='deploy'", 0)
		f.count(t, "tasks", 0)
		r, path := start()
		g.advance(field(r, "id"))
		f.count(t, "project_operation_calls", 0)
		executed := f.create(path+"/execute", object{})
		if executed["status"] != "SUCCESS" || f.create(path+"/execute", object{})["runId"] != executed["runId"] {
			t.Fatal(executed)
		}
		done := g.advance(field(r, "id"))
		if done["status"] != "SUCCESS" || opStep(done)["childRunId"] != executed["runId"] || at(done, "outputs", "seen") != "v2.3" {
			t.Fatal(done)
		}
		f.count(t, "project_operation_calls", 1)
		f.count(t, "execution_flow_runs where trigger_type='FLOW_CALL' and version=2", 1)
	})
}

func TestProjectOperationCrossProject(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		g := f.graph()
		g.publish(operationEntry("deploy", "FLOW_CALL", nil, true))
		id := "op-" + uuid.NewString()
		f.setOp(id, 0, testOperation("跨项目", "deploy", 2, "FLOW_CALL", operationCaller{Flow: "parent"}))
		other := field(f.create("projects", object{"name": "other", "slug": "other", "workspace": workspaceOptions{Flows: true}}), "id")
		core := *f.ruleFixture
		core.base = "projects/" + other + "/execution-graph"
		core.project = other
		foreign := &graphFixture{&core, t}
		def := operationParent("parent", id, 1)
		if issues := items(foreign.request("POST", "/validate", object{"definition": def}, 201)["issues"]); len(issues) == 0 {
			t.Fatal("implicit foreign access")
		}
		f.setOp(id, 1, testOperation("跨项目", "deploy", 2, "FLOW_CALL", operationCaller{Project: other, Flow: "parent"}))
		foreign.publish(operationParent("parent", id, 2))
		r := foreign.callParent("parent", 1)
		child := field(opStep(r), "childRunId")
		if child == "" || r["status"] != "WAITING" {
			t.Fatal(r)
		}
		if actual := g.advance(child); actual["status"] != "WAITING" || at(actual, "operation", "callerProjectId") != other {
			t.Fatal(actual)
		}
		if v := foreign.callParent("parent", 1); v["status"] != "FAILED" || !strings.Contains(encode(v), "并发上限") {
			t.Fatal(v)
		}
		f.count(t, "project_operation_calls", 1)
		if v := foreign.request("POST", "/runs/"+field(r, "id")+"/cancel", object{}, 201); v["status"] != "CANCELLED" {
			t.Fatal(v)
		}
		f.count(t, "execution_flow_runs where status='CANCELLED'", 2)
		r = foreign.callParent("parent", 1)
		child = field(opStep(r), "childRunId")
		f.api("POST", f.ops()+"/"+id+"/disable", object{"expectedRevision": 2}, 200)
		if v := g.advance(child); v["status"] != "CANCELLED" {
			t.Fatal(v)
		}
		foreign.request("POST", "/flows/parent/preview", object{"version": 1}, 409)
		f.count(t, "project_operation_calls", 2)
	})
}
