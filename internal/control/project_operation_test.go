package control

import (
	"github.com/google/uuid"
	"strings"
	"testing"
)

func (f *nodeFixture) ops() string { return "projects/" + f.project + "/workspace/operations" }
func (f *nodeFixture) setOp(id string, rev int, spec object) object {
	f.t.Helper()
	b := object{"id": id, "expectedRevision": rev, "spec": spec}
	check := obj(f.api("POST", f.ops()+"/check", b, 200))
	b["expectedContract"] = check["contract"]
	return obj(f.api("PUT", f.ops(), b, 200))
}
func testOperation(name, flow string, v int, source string, callers ...operationCaller) object {
	return object{"name": name, "description": "受控入口", "flowId": flow, "version": v, "userIds": []string{"u"}, "allowedSources": []string{source}, "callers": append([]operationCaller{}, callers...), "timeoutSeconds": 600, "maxConcurrent": 1}
}
func operationEntry(id, source string, extra object, wait bool) object {
	start := object{"allowedSources": []string{source}, "parameters": []object{{"key": "VERSION", "kind": "TEXT", "required": true, "maxLength": 12}}}
	for k, v := range extra {
		start[k] = v
	}
	middle := graphStep("log", "LOG", object{"message": "fixed-v2"})
	if wait {
		middle = graphStep("sleep", "DELAY", object{"delaySeconds": 600})
	}
	return graphCanvas([]any{graphStep(id, "START", object{"start": start}), middle, graphStep("end", "END", object{"reads": []object{refValue("value", "PARAMETER", "VERSION", "TEXT", "FAIL")}})}, []any{edge(id, field(middle, "id")), edge(field(middle, "id"), "end")}, []any{graphEnd(id, "end")})
}
func operationParent(entry, op string, rev int) object {
	return graphCanvas([]any{graphStep(entry, "START", object{"start": object{"parameters": []object{{"key": "TAG", "kind": "TEXT", "required": true, "defaultValue": "v2.3"}}}}),
		graphStep("call", "FLOW_CALL", object{"stepVersion": 2, "operationCall": object{"operationId": op, "revision": rev, "parameters": object{}, "outputs": object{"value": "TEXT"}}, "reads": []object{refValue("VERSION", "PARAMETER", "TAG", "TEXT", "FAIL")}}),
		graphStep("finish", "END", object{"reads": []object{refValue("seen", "STEP", "value", "TEXT", "FAIL", "call")}})}, []any{edge(entry, "call"), edge("call", "finish")}, []any{graphEnd(entry, "finish")})
}
func (g *graphFixture) publishNext(v int, d object) {
	g.t.Helper()
	g.request("PUT", "/draft", object{"expectedRevision": v - 1, "definition": d}, 200)
	if issues := items(g.request("POST", "/validate", object{"definition": d}, 201)["issues"]); len(issues) > 0 {
		g.t.Fatal(issues)
	}
	g.request("POST", "/publish", object{"expectedRevision": v}, 201)
}
func (g *graphFixture) callParent(flow string, version int) object {
	g.t.Helper()
	path := "/flows/" + flow + "/"
	b := object{"version": version}
	v := g.request("POST", path+"preview", b, 201)
	b["idempotencyKey"], b["expectedConfigurationHash"] = uuid.NewString(), v["configurationHash"]
	return g.request("POST", path+"run", b, 201)
}
func opStep(r object) object { return findObject(items(r["nodes"]), "nodeId", "call") }

func TestProjectOperationManual(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		g := f.graph()
		d := operationEntry("room", "MANUAL", nil, false)
		g.publish(d)
		id := "op-" + uuid.NewString()
		spec := testOperation("会议模式", "room", 2, "MANUAL")
		op := f.setOp(id, 0, spec)
		if at(op, "outputs", "value") != "TEXT" || len(items(op["parameters"])) != 1 {
			t.Fatal(op)
		}
		obj(items(at(d, "canvas", "nodes"))[1])["message"] = "changed-v3"
		g.publishNext(3, d)
		path := f.ops() + "/" + id
		if v := items(f.api("GET", f.ops(), nil, 200)); len(v) != 1 || at(v[0], "canRun") != true {
			t.Fatal(v)
		}
		for _, bad := range []object{{}, {"VERSION": 42}, {"VERSION": "token=abc"}, {"VERSION": "abcdefghijklmnop"}, {"VERSION": "x", "other": true}} {
			f.api("POST", path+"/preview", object{"revision": 1, "parameters": bad}, 400)
		}
		f.count(t, "execution_flow_runs", 0)
		b := object{"revision": 1, "parameters": object{"VERSION": "demo"}}
		p := obj(f.api("POST", path+"/preview", b, 200))
		b["expectedConfigurationHash"], b["idempotencyKey"] = p["configurationHash"], "manual"
		r := f.create(path+"/run", b)
		if r["version"] != float64(2) || r["status"] != "SUCCESS" || at(r, "outputs", "value") != "demo" || at(r, "operation", "operationId") != id || !strings.Contains(encode(r), "fixed-v2") {
			t.Fatal(r)
		}
		if f.create(path+"/run", b)["id"] != r["id"] {
			t.Fatal("manual duplicated")
		}
		f.count(t, "project_operation_calls", 1)
		f.count(t, "execution_flow_runs", 1)
		f.api("POST", path+"/disable", object{"expectedRevision": 1}, 200)
		f.api("POST", path+"/run", b, 409)
		if got := g.request("GET", "/runs/"+field(r, "id"), nil, 200); at(got, "operation", "revision") != float64(1) {
			t.Fatal(got)
		}
	})
}

func TestProjectOperationCall(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		g := f.graph()
		g.publish(operationEntry("deploy", "FLOW_CALL", nil, false))
		id := "op-" + uuid.NewString()
		f.setOp(id, 0, testOperation("部署指定版本", "deploy", 2, "FLOW_CALL", operationCaller{Flow: "parent"}))
		f.api("POST", f.ops()+"/"+id+"/preview", object{"revision": 1, "parameters": object{"VERSION": "manual"}}, 403)
		g.request("POST", "/flows/deploy/preview", object{"version": 2}, 403)
		bad := operationParent("intruder", id, 1)
		if issues := items(g.request("POST", "/validate", object{"definition": bad}, 201)["issues"]); len(issues) == 0 {
			t.Fatal("caller scope bypass")
		}
		g.publishNext(3, operationParent("parent", id, 1))
		g.request("POST", "/flows/parent/preview", object{"version": 3, "inputs": object{"parameters": object{"input:TAG": "longer-than-the-child-limit"}}}, 400)
		f.count(t, "execution_flow_runs", 0)
		r := g.callParent("parent", 3)
		child := field(opStep(r), "childRunId")
		if child == "" || r["status"] != "WAITING" {
			t.Fatal(r)
		}
		for i := 0; i < 3; i++ {
			g.advance(field(r, "id"))
		}
		f.count(t, "execution_flow_runs", 2)
		f.count(t, "project_operation_calls", 1)
		actual := g.advance(child)
		if actual["status"] != "SUCCESS" || at(actual, "operation", "parentRunId") != r["id"] || actual["version"] != float64(2) || at(actual, "outputs", "value") != "v2.3" {
			t.Fatal(actual)
		}
		done := g.advance(field(r, "id"))
		if done["status"] != "SUCCESS" || at(done, "outputs", "seen") != "v2.3" || at(opStep(done), "output", "value") != "v2.3" {
			t.Fatal(done)
		}
		f.count(t, "execution_flow_runs", 2)
	})
}
