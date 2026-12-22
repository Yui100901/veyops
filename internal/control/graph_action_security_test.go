package control

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/google/uuid"
)

func (f *actionFixture) testLight(id string) *atomic.Int32 {
	f.registerTestEndpoint(id, "DISPATCH", "RECEIPT")
	adapter := f.q.api.protocols[id]
	var sent atomic.Int32
	adapter.Send = func(ctx context.Context, c device.Command) (device.Delivery, error) {
		sent.Add(1)
		src := device.Source{Protocol: id, Endpoint: id, External: c.External, Revision: 1}
		result := frame(c.OperationID, c.OperationID, "SUCCESS")
		result["capability"] = object{"key": c.Capability, "version": 1}
		if c.Capability == "light.auto" {
			result["result"] = object{"enabled": true}
		}
		_, err := f.q.api.ingest(ctx, src, []byte(encode(result)))
		if err != nil {
			f.t.Error(err)
		}
		return device.Delivery{Acknowledged: true}, err
	}
	f.q.api.protocols[id] = adapter
	return &sent
}

func TestFlowActionAdapterSwitch(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		cfg, _ := f.flowPermit(false)
		old := f.peer(func(object) string { return "SUCCESS" })
		g.publish(actionCanvas(cfg))
		before := g.run("start", "gateway", nil)
		stop := f.workerSlots(1)
		f.waitDeviceStatus(lampTask(before), "SUCCESS")
		stop()
		if done := g.advance(field(before, "id")); done["status"] != "SUCCESS" {
			t.Fatal(done["nodes"])
		}
		req := object{"version": 2}
		plan := g.request("POST", "/flows/start/preview", req, 201)
		wire := f.testLight("lab")
		f.bindChannels(f.a, "power.set", controlChannels("lab", "light")...)
		g.request("POST", "/flows/start/run", object{"version": 2, "idempotencyKey": "stale", "expectedConfigurationHash": plan["configurationHash"]}, 409)
		after := g.run("start", "adapter", nil)
		f.workerSlots(1)
		f.waitDeviceStatus(lampTask(after), "SUCCESS")
		if done := g.advance(field(after, "id")); done["status"] != "SUCCESS" || old.Load() != 1 || wire.Load() != 1 {
			t.Fatal(done["nodes"])
		}
		f.count(t, "execution_graph_versions", 2)
	})
}

func TestFlowActionProtected(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		cfg, _ := f.flowPermit(false)
		g.publish(actionCanvas(cfg))
		reviewer := uuid.NewString()
		f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at)values(?,'reviewer','x','OPERATOR',0,0)", reviewer)
		env := obj(f.api("PUT", "access/environments", object{"name": "production", "projectId": f.project, "flowIds": []string{"start"}, "serverIds": []string{f.server}}, 200))
		f.api("PUT", "access/environments/"+field(env, "id")+"/protection", object{"enabled": true, "revision": "", "environmentRevision": env["revision"], "approverIds": []string{reviewer}}, 200)
		plan := g.request("POST", "/flows/start/preview", object{"version": 2}, 201)
		g.request("POST", "/flows/start/run", object{"version": 2, "idempotencyKey": "unapproved", "expectedConfigurationHash": plan["configurationHash"]}, 403)
		f.count(t, "execution_flow_runs", 0)
		f.count(t, "tasks", 0)
	})
}

func TestFlowActionRuleAuthority(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		wire := f.testLight("lab")
		cap := nodeActionDef("light.auto", nodeOnField())
		cap["policy"] = object{"automation": true, "approval": "INDEPENDENT"}
		cap["result"] = []object{{"key": "enabled", "label": "开关", "type": "boolean"}}
		f.create("node-capabilities", cap)
		f.create("node-types", object{"id": "light", "name": "light", "categoryId": "iot", "state": "PUBLISHED", "defaults": []object{nodeRef("light.auto")}})
		lamp := f.device("light", "L")
		f.bindChannels(lamp, "light.auto", controlChannels("lab", "lamp")...)
		input := object{"name": "API", "flowId": "start", "kind": "API", "enabled": false, "version": 1}
		rule := field(g.request("POST", "/triggers", input, 201), "id")
		token := f.grantAccount("reviewer", "OPERATOR", f.project)
		terms := manualGrant("u", lamp)
		terms.Purpose, terms.Rule, terms.Entry, terms.Capability.ID, terms.Approver = "AUTOMATE", rule, "start", "light.auto", "reviewer"
		path := f.issueProjectGrant(f.project, terms)
		cfg := actionInput(object{"nodeId": lamp}, "light.auto", object{"on": true})
		cfg["grantId"], cfg["timeoutSeconds"], cfg["outputField"] = path[len(grantsURL(f.project))+1:], 60, "enabled"
		def := actionCanvas(cfg)
		if len(items(g.request("POST", "/validate", object{"definition": def}, 201)["issues"])) == 0 {
			t.Fatal("pending grant accepted")
		}
		root := f.token
		f.token = token
		f.api("POST", path+"/approve", object{"expectedRevision": 1}, 200)
		f.token = root
		g.publish(def)
		input["enabled"], input["version"] = true, 2
		g.request("POST", "/flows/start/preview", object{"version": 2}, 403)
		link := "/triggers/" + rule
		g.request("PATCH", link, input, 200)
		start := func(event string) object {
			out := g.request("POST", link+"/invoke", object{"eventId": event}, 202)
			if out["status"] != "QUEUED" {
				t.Fatal(out)
			}
			return g.advance(field(out, "runId"))
		}
		run := start("first")
		task := lampTask(run)
		if task == "" {
			t.Fatal(run["nodes"])
		}
		stop := f.workerSlots(1)
		f.waitDeviceStatus(task, "SUCCESS")
		stop()
		done := g.advance(field(run, "id"))
		if at(findObject(items(done["nodes"]), "nodeId", "lamp"), "output", "boolean") != true {
			t.Fatal(done["nodes"])
		}
		f.count(t, "project_grant_usage where source='RULE' and entry_id='start' and rule_id=?", 1, rule)
		next := start("disable")
		input["enabled"] = false
		g.request("PATCH", link, input, 200)
		f.workerSlots(1)
		f.waitDeviceStatus(lampTask(next), "FAILED")
		if wire.Load() != 1 {
			t.Fatal("disabled rule sent")
		}
	})
}
