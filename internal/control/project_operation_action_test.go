package control

import (
	"github.com/google/uuid"
	"testing"
)

func TestProjectOperationDevice(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := &actionFixture{nodeFixture: newNodeFixture(t, driver, location)}
		f.q.api.NodeActionReady = func() bool { return true }
		action := nodeActionDef("power.set", nodeOnField())
		action["policy"] = object{"automation": true}
		f.create("node-capabilities", action)
		f.create("node-types", object{"id": "light", "name": "灯", "categoryId": "iot", "state": "PUBLISHED", "defaults": []object{nodeRef("power.set")}})
		f.a = f.device("light", "会议灯")
		f.gateway = f.registerGateway("会议室")
		f.ga = f.link(f.a, field(f.gateway, "id"), "A")
		id := "op-" + uuid.NewString()
		terms := manualGrant("u", f.a)
		terms.Purpose, terms.Entry, terms.Rule = "AUTOMATE", "start", id
		grant := f.issueProjectGrant(f.project, terms)
		cfg := powerAction(object{"nodeId": f.a})
		cfg["grantId"], cfg["timeoutSeconds"] = fixtureGrantID(grant), 60
		g := f.graph()
		d := actionCanvas(cfg)
		obj(items(at(d, "canvas", "nodes"))[0])["start"] = object{"allowedSources": []string{"FLOW_CALL"}}
		g.publish(d)
		f.setOp(id, 0, testOperation("会议灯光", "start", 2, "FLOW_CALL", operationCaller{Flow: "parent"}))
		caller := operationParent("parent", id, 1)
		n := items(at(caller, "canvas", "nodes"))
		delete(obj(n[1]), "reads")
		obj(at(n[1], "operationCall"))["outputs"] = object{"succeeded": "NUMBER"}
		obj(n[2])["reads"] = []object{refValue("count", "STEP", "succeeded", "NUMBER", "FAIL", "call")}
		g.publishNext(3, caller)
		calls := f.peer(func(object) string { return "SUCCESS" })
		invoke := func() (string, string, string) {
			t.Helper()
			r := g.callParent("parent", 3)
			child := field(opStep(r), "childRunId")
			resp := g.advance(child)
			if lampTask(resp) == "" {
				t.Fatal(resp)
			}
			return field(r, "id"), child, lampTask(resp)
		}
		parent, child, task := invoke()
		stop := f.workerSlots(1)
		f.waitDeviceStatus(task, "SUCCESS")
		stop()
		g.advance(child)
		if v := g.advance(parent); v["status"] != "SUCCESS" || at(v, "outputs", "count") != float64(1) {
			t.Fatal(v)
		}
		parent, child, task = invoke()
		f.api("POST", grant+"/revoke", object{"expectedRevision": 1}, 200)
		stop = f.workerSlots(1)
		f.waitDeviceStatus(task, "FAILED")
		stop()
		g.advance(child)
		if v := g.advance(parent); v["status"] != "FAILED" || calls.Load() != 1 {
			t.Fatal(v)
		}
		g.request("POST", "/flows/parent/preview", object{"version": 3}, 403)
		f.count(t, "project_operation_calls", 2)
	})
}

func TestProjectOperationManualDeviceRevoked(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		cfg, _ := f.flowPermit(false)
		g := f.graph()
		g.publish(actionCanvas(cfg))
		id := "op-" + uuid.NewString()
		f.setOp(id, 0, testOperation("机柜供电", "start", 2, "MANUAL"))
		calls := f.peer(func(object) string { return "SUCCESS" })
		path := f.ops() + "/" + id
		b := object{"revision": 1}
		v := obj(f.api("POST", path+"/preview", b, 200))
		b["expectedConfigurationHash"], b["idempotencyKey"] = v["configurationHash"], "before-disable"
		r := f.create(path+"/run", b)
		task := lampTask(r)
		if task == "" {
			t.Fatal(r)
		}
		f.api("POST", path+"/disable", object{"expectedRevision": 1}, 200)
		stop := f.workerSlots(1)
		f.waitDeviceStatus(task, "FAILED")
		stop()
		g.advance(field(r, "id"))
		if calls.Load() != 0 {
			t.Fatal("disabled operation dispatched")
		}
		f.count(t, "node_action_targets where sent_at is null", 1)
	})
}
