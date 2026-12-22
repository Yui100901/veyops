package control

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func chainedCall(entry, id string) object {
	d := operationParent(entry, id, 1)
	nodes := items(at(d, "canvas", "nodes"))
	obj(at(nodes[0], "start"))["parameters"] = []object{{"key": "VERSION", "kind": "TEXT", "required": true, "defaultValue": "v2.3"}}
	obj(nodes[1])["reads"] = []object{refValue("VERSION", "PARAMETER", "VERSION", "TEXT", "FAIL")}
	obj(nodes[2])["reads"] = []object{refValue("value", "STEP", "value", "TEXT", "FAIL", "call")}
	return d
}
func TestProjectOperationRecursion(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		g := f.graph()
		g.publish(operationEntry("A", "FLOW_CALL", nil, false))
		id := "op-" + uuid.NewString()
		f.api("POST", f.ops()+"/check", object{"id": id, "expectedRevision": 0, "spec": testOperation("A", "A", 2, "FLOW_CALL", operationCaller{Flow: "A"})}, 400)
		f.setOp(id, 0, testOperation("A", "A", 2, "FLOW_CALL", operationCaller{Flow: "B"}))
		g.publishNext(3, chainedCall("B", id))
		id = "op-" + uuid.NewString()
		f.setOp(id, 0, testOperation("B", "B", 3, "FLOW_CALL", operationCaller{Flow: "A"}, operationCaller{Flow: "c2"}))
		validate := func(d object, want string) {
			t.Helper()
			issues := g.request("POST", "/validate", object{"definition": d}, 201)["issues"]
			if !strings.Contains(encode(issues), want) {
				t.Fatal(issues)
			}
		}
		validate(chainedCall("A", id), "递归")
		for i := 2; i <= 5; i++ {
			name := fmt.Sprint("c", i)
			g.publishNext(i+2, chainedCall(name, id))
			id = "op-" + uuid.NewString()
			f.setOp(id, 0, testOperation(name, name, i+2, "FLOW_CALL", operationCaller{Flow: fmt.Sprint("c", i+1)}))
		}
		validate(chainedCall("c6", id), "嵌套")
		f.count(t, "execution_flow_runs", 0)
		r := g.callParent("c5", 7)
		for range 5 {
			var child string
			if e := f.q.row("select id from execution_flow_runs where status='QUEUED'").Scan(&child); e != nil {
				t.Fatal(e)
			}
			g.advance(child)
		}
		if done := g.advance(field(r, "id")); done["status"] != "SUCCESS" || at(done, "outputs", "value") != "v2.3" {
			t.Fatal(done)
		}
		f.count(t, "project_operation_calls", 5)
	})
}

func TestProjectOperationTimeout(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		g := f.graph()
		g.publish(operationEntry("deploy", "FLOW_CALL", nil, true))
		id := "op-" + uuid.NewString()
		spec := testOperation("挂起", "deploy", 2, "FLOW_CALL", operationCaller{Flow: "parent"})
		f.setOp(id, 0, spec)
		g.publishNext(3, operationParent("parent", id, 1))
		r := g.callParent("parent", 3)
		child := field(opStep(r), "childRunId")
		g.advance(child)
		f.put(t, "update execution_node_runs set started_at=started_at-601000 where run_id=? and node_id='call'", r["id"])
		g.advance(field(r, "id"))
		g.advance(child)
		if done := g.advance(field(r, "id")); done["status"] != "TIMED_OUT" {
			t.Fatal(done)
		}
		r = g.callParent("parent", 3)
		child = field(opStep(r), "childRunId")
		f.put(t, "update execution_flow_runs set status='NEEDS_ATTENTION',finished_at=? where id=?", now(), child)
		if done := g.advance(field(r, "id")); done["status"] != "NEEDS_ATTENTION" {
			t.Fatal(done)
		}
		f.count(t, "project_operation_calls", 2)
	})
}
