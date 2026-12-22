package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func eventLamp(f *nodeFixture) (*actionFixture, string) {
	t := f.t
	t.Helper()
	power := nodeActionDef("power.set", nodeOnField())
	power["policy"] = object{"automation": true}
	f.create("node-capabilities", power)
	f.create("node-capabilities", climateDef())
	f.create("node-types", object{"id": "lamp", "name": "温控灯", "categoryId": "iot", "state": "PUBLISHED", "defaults": []object{nodeRef("power.set"), nodeRef("climate.report")}})
	lamp := f.device("lamp", "灯 A")
	gateway := f.registerGateway("展厅")
	ga := f.link(lamp, field(gateway, "id"), "socket-A")
	token := f.identity(lamp, "climate.report", "REPORT", "ISSUE")
	f.q.api.NodeActionReady = func() bool { return true }
	return &actionFixture{nodeFixture: f, a: lamp, ga: ga, gateway: gateway}, token
}
func TestEventFlowAutomation(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f, token := eventLamp(newNodeFixture(t, driver, location))
		g := f.graph()
		calls := f.peer(func(object) string { return "SUCCESS" })
		rule := field(g.request("GET", "/event-triggers", nil, 200), "suggestedId")
		terms := manualGrant("u", f.a)
		terms.Purpose, terms.Rule, terms.Entry = "AUTOMATE", rule, "start"
		permit := f.issueProjectGrant(f.project, terms)
		action := powerAction(object{"nodeId": f.a})
		action["grantId"], action["timeoutSeconds"] = permit[strings.LastIndex(permit, "/")+1:], 90
		def := actionCanvas(action)
		obj(items(at(def, "canvas", "nodes"))[0])["start"] = object{"allowedSources": []string{"RESOURCE_EVENT"}}
		g.publish(def)
		grant := f.observationGrant(f.a, "climate.report", "SUBSCRIBE", "temperature")
		prop := f.create(grantsURL(f.project)+"/"+grant+"/property-rules", object{"enabled": true, "condition": object{"mode": "CHANGE", "field": "temperature"}})
		spec := flowEventSpec{Name: "温度变化开灯", Entry: "start", Version: 2, Grant: grant, Origin: "PROPERTY", Property: field(prop, "id"), Topic: "property.changed", TypeVersion: 1, Field: "temperature", Age: 120}
		g.request("POST", "/event-triggers/preflight", object{"id": rule, "rule": spec}, 400)
		spec.Cooldown = 1
		g.request("POST", "/event-triggers/preflight", object{"id": "ev-" + uuid.NewString(), "rule": spec}, 403)
		g.eventRule(rule, spec)
		report := func(value float64, op string) {
			t.Helper()
			msg := climateMessage(uuid.NewString(), now(), value, 23)
			if op != "" {
				msg["operationId"] = op
			}
			f.devicePost("nodes/"+f.a+"/reports", token, msg, 200)
		}
		report(10, "")
		report(11, "")
		g.sweepEvents(now())
		first := g.lastEvent(rule)
		if first["status"] != "DELIVERED" {
			t.Fatal(first)
		}
		run := field(first, "runId")
		task := lampTask(g.advance(run))
		if task == "" {
			t.Fatal(g.advance(run)["nodes"])
		}
		stop := f.workerSlots(1)
		f.waitDeviceStatus(task, "SUCCESS")
		stop()
		if result := g.advance(run); result["status"] != "SUCCESS" {
			t.Fatal(result["nodes"])
		}
		f.put(t, "update flow_event_starts set started_at=1")
		report(12, f.op(task, f.a))
		g.sweepEvents(now())
		feedback := g.lastEvent(rule)
		if feedback["status"] != "SUPPRESSED" || !strings.Contains(field(feedback, "reason"), "回环") || feedback["traceId"] != first["traceId"] || feedback["causeId"] != first["eventId"] || feedback["depth"] != float64(1) {
			t.Fatal(feedback)
		}
		f.count(t, "tasks", 1)
		f.count(t, "execution_flow_runs", 1)

		// Withdrawal after admission, before advancement.
		report(13, "")
		g.sweepEvents(now())
		next := g.lastEvent(rule)
		if next["status"] != "DELIVERED" {
			t.Fatal(next)
		}
		g.request("POST", "/event-triggers/"+rule+"/pause", object{"expectedRevision": 1}, 200)
		if v := g.advance(field(next, "runId")); v["status"] != "FAILED" {
			t.Fatal(v["nodes"])
		}
		f.count(t, "tasks", 1)
		if calls.Load() != 1 {
			t.Fatal("feedback or paused rule reached the gateway")
		}
	})
}
