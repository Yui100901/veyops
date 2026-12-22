package control

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/taskworker"
)

func (f *nodeFixture) graph() *graphFixture {
	f.base = strings.TrimSuffix(f.base, "/triggers")
	return &graphFixture{f.ruleFixture, f.t}
}

func (f *actionFixture) flowPermit(group bool) (object, string) {
	terms := manualGrant("u", f.a)
	cfg := powerAction(object{"nodeId": f.a})
	if group {
		terms.Ref = newResourceRef("NODE_GROUP", field(f.rack, "id"))
		cfg = f.whole()
		cfg["policy"] = batchPolicy()
	}
	path := f.issueProjectGrant(f.project, terms)
	cfg["grantId"], cfg["timeoutSeconds"] = path[strings.LastIndex(path, "/")+1:], 90
	return cfg, path
}

func actionCanvas(cfg object) object {
	return graphCanvas([]any{graphStep("start", "START"), graphStep("lamp", "RESOURCE_ACTION", object{"resourceAction": cfg}), graphStep("end", "END", object{"reads": []object{refValue("succeeded", "STEP", "success", "NUMBER", "FAIL", "lamp")}})}, []any{edge("start", "lamp"), edge("lamp", "end")}, []any{graphEnd("start", "end")})
}
func lampTask(r object) string {
	return field(findObject(items(r["nodes"]), "nodeId", "lamp"), "taskId")
}

func TestFlowResourceAction(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		single, _ := f.flowPermit(false)
		group, _ := f.flowPermit(true)
		calls := f.peer(func(object) string { return "SUCCESS" })
		if catalog := g.request("GET", "/catalog", nil, 200); len(items(catalog["actionGrants"])) != 2 {
			t.Fatal("missing available grants")
		}
		def := graphCanvas([]any{graphStep("start", "START"), graphStep("power", "BOOLEAN_VALUE", object{"settings": object{"value": true}}), graphStep("one", "RESOURCE_ACTION", object{"resourceAction": single, "reads": []object{refValue("on", "STEP", "value", "BOOLEAN", "FAIL", "power")}}), graphStep("lamp", "RESOURCE_ACTION", object{"resourceAction": group}), graphStep("end", "END", object{"reads": []object{refValue("succeeded", "STEP", "success", "NUMBER", "FAIL", "lamp")}})},
			[]any{edge("start", "power"), edge("power", "one"), edge("one", "lamp"), edge("lamp", "end")}, []any{graphEnd("start", "end")})
		single["parameters"] = object{}
		g.publish(def)
		run := g.run("start", "lights", nil)
		id := field(run, "id")
		first := field(findObject(items(run["nodes"]), "nodeId", "one"), "taskId")
		if first == "" || run["status"] != "WAITING" {
			t.Fatalf("initial %v", run["nodes"])
		}
		for range 3 {
			g.advance(id)
		}
		f.count(t, "tasks where origin='FLOW' and project_id=?", 1, f.project)
		f.count(t, "project_grant_usage where source='FLOW' and task_id=?", 1, first)
		stop := f.workerSlots(1)
		detail := f.waitDeviceStatus(first, "SUCCESS")
		stop()
		if at(detail, "nodeAction", "source", "flow", "runId") != id || detail["flowNodeId"] != "one" || at(detail, "nodeAction", "source", "flow", "version") != float64(2) {
			t.Fatal(detail)
		}
		next := g.advance(id)
		second := lampTask(next)
		if second == "" || next["status"] != "WAITING" {
			t.Fatal(next["nodes"])
		}
		stop = f.workerSlots(1)
		f.waitDeviceStatus(second, "SUCCESS")
		stop()
		done := g.advance(id)
		out := obj(findObject(items(done["nodes"]), "nodeId", "lamp")["output"])
		if done["status"] != "SUCCESS" || out["success"] != float64(2) || len(items(out["batches"])) != 2 || len(items(out["operations"])) != 2 || strings.Contains(encode(done), testGatewaySecret) || strings.Contains(encode(done), "parametersSealed") {
			t.Fatal(done["nodes"])
		}
		g.advance(id)
		if calls.Load() != 3 {
			t.Fatal("dispatch count", calls.Load())
		}
		f.count(t, "node_action_targets", 3)
		f.count(t, "tasks", 2)
	})
}

func TestFlowActionAuthorization(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		cfg, path := f.flowPermit(false)
		calls := f.peer(func(object) string { return "SUCCESS" })
		cfg["source"] = object{"flow": object{"runId": "fake"}}
		g.request("PUT", "/draft", object{"expectedRevision": 1, "definition": actionCanvas(cfg)}, 400)
		delete(cfg, "source")
		cfg["parameters"] = object{"on": false}
		if issues := items(g.request("POST", "/validate", object{"definition": actionCanvas(cfg)}, 201)["issues"]); len(issues) == 0 || at(issues[0], "nodeId") != "lamp" {
			t.Fatal("out of scope action", issues)
		}
		cfg["parameters"] = object{"on": true}
		g.publish(actionCanvas(cfg))
		run := g.run("start", "deny", nil)
		id, task := field(run, "id"), lampTask(run)
		f.api("POST", path+"/revoke", object{"expectedRevision": 1}, 200)
		f.workerSlots(1)
		f.waitDeviceStatus(task, "FAILED")
		if done := g.advance(id); done["status"] != "FAILED" || calls.Load() != 0 {
			t.Fatal(done["nodes"])
		}
		f.count(t, "node_action_targets where sent_at is null", 1)
	})
}

func TestFlowActionRetry(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		cfg, path := f.flowPermit(true)
		cfg["target"] = object{"dynamic": object{"typeId": "plug", "groupId": f.rack["id"]}}
		var fixed atomic.Bool
		calls := f.peer(func(o object) string {
			if o["nodeId"] == f.a && !fixed.Load() {
				return "FAILED"
			}
			return "SUCCESS"
		})
		g.publish(actionCanvas(cfg))
		run := g.run("start", "retry", nil)
		task := lampTask(run)
		f.workerSlots(1)
		f.waitDeviceStatus(task, "PARTIAL_FAILED")
		url := path + "/actions/retry-preview"
		f.api("POST", url, retryIDs(task, f.a), 403)
		done := g.advance(field(run, "id"))
		if at(findObject(items(done["nodes"]), "nodeId", "lamp"), "output", "failed") != float64(1) {
			t.Fatal(done["nodes"])
		}
		f.api("POST", retryPreviewPath, retryIDs(task, f.a), 403)
		f.api("POST", url, retryIDs(task, f.b), 409)
		first := f.get("tasks/" + task)
		if at(items(first["nodeTargets"])[1], "canRetry") != true {
			t.Fatal(first["nodeTargets"])
		}
		p := obj(f.api("POST", url, retryIDs(task, f.a), 200))
		// A source task cannot be lent to an operator after its entry is closed.
		gated := actionCanvas(cfg)
		obj(items(at(gated, "canvas", "nodes"))[0])["start"] = object{"allowedSources": []string{"CRON"}}
		g.request("PUT", "/draft", object{"definition": gated, "expectedRevision": 2}, 200)
		g.request("POST", "/publish", object{"expectedRevision": 3}, 201)
		f.api("POST", url, retryIDs(task, f.a), 403)
		f.api("POST", path+"/actions/execute", confirmAction(p), 403)
		f.count(t, "tasks", 1)
		g.request("PUT", "/draft", object{"definition": actionCanvas(cfg), "expectedRevision": 3}, 200)
		g.request("POST", "/publish", object{"expectedRevision": 4}, 201)
		p = obj(f.api("POST", url, retryIDs(task, f.a), 200))
		fixed.Store(true)
		retry := field(f.create(path+"/actions/execute", confirmAction(p)), "taskId")
		if detail := f.waitDeviceStatus(retry, "SUCCESS"); detail["sourceTaskId"] != task || at(detail, "nodeAction", "source", "flow") != nil || calls.Load() != 3 {
			t.Fatal(detail)
		}
		f.api("POST", url, retryIDs(task, f.a), 409)
	})
}

func TestFlowActionCancel(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		cfg, _ := f.flowPermit(true)
		calls := f.peer(func(object) string { return "ACCEPTED" })
		g.publish(actionCanvas(cfg))
		run := g.run("start", "cancel", nil)
		id, task := field(run, "id"), lampTask(run)
		f.workerSlots(1)
		f.waitOperation(f.op(task, f.b), "ACCEPTED")
		g.request("POST", "/runs/"+id+"/cancel", object{}, 201)
		f.waitDeviceStatus(task, "NEEDS_ATTENTION")
		done := g.advance(id)
		if done["status"] != "NEEDS_ATTENTION" || calls.Load() != 1 {
			t.Fatal(done["status"], done["nodes"])
		}
		f.count(t, "node_action_targets where sent_at is null and status='CANCELLED'", 1)
		f.count(t, "node_action_targets where status='NEEDS_ATTENTION'", 1)
	})

}
func TestFlowActionExpiryAndForgery(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		cfg, _ := f.flowPermit(false)
		cfg["timeoutSeconds"] = 1
		g.publish(actionCanvas(cfg))
		run := g.run("start", "expire", nil)
		id, task := field(run, "id"), lampTask(run)
		f.put(t, "update tasks set origin='USER' where id=?", task)
		q := taskworker.NewQueue(f.q.api.Database)
		q.NodeActions = f.q.api
		if q.CheckHandoff(t.Context(), true) == nil {
			t.Fatal("user claimed a flow source")
		}
		f.put(t, "update tasks set origin='FLOW' where id=?", task)
		time.Sleep(1050 * time.Millisecond)
		done := g.advance(id)
		if state := at(findObject(items(done["nodes"]), "nodeId", "lamp"), "status"); state != "TIMED_OUT" {
			t.Fatal(state, done["nodes"])
		}
		f.waitDeviceStatus(task, "CANCELLED")
		f.count(t, "node_action_targets where sent_at is null and status='CANCELLED'", 1)
	})
}
