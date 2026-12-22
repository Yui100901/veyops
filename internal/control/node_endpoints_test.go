package control

import (
	"strings"
	"testing"
)

func (f *nodeFixture) registerTestEndpoint(id string, purposes ...string) {
	f.t.Helper()
	if f.q.api.protocols == nil {
		f.q.api.protocols = map[string]nodeProtocol{}
	}
	f.q.api.protocols[id] = nodeProtocol{Module: "nodes", Purposes: purposes}
	f.put(f.t, "insert into node_endpoints(id,name,protocol,status,created_at,updated_at)values(?,?,?,'ACTIVE',1,1)", id, id, id)
}
func (f *nodeFixture) routeInput(node, key string, routes ...routeSpec) object {
	return object{"id": key, "version": 1, "routes": routes, "expectedRevision": f.get("nodes/" + node + "/routes")["revision"]}
}
func (f *nodeFixture) bindChannels(node, key string, routes ...routeSpec) object {
	f.t.Helper()
	path := "nodes/" + node + "/routes"
	o := f.routeInput(node, key, routes...)
	preview := obj(f.api("POST", path+"/preview", o, 200))
	o["stamp"] = preview["stamp"]
	return obj(f.api("PUT", path, o, 200))
}
func controlChannels(ep, external string) []routeSpec {
	return []routeSpec{{"DISPATCH", ep, external, nil}, {"RECEIPT", ep, external, nil}}
}
func TestNodeEndpoints(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		f.registerTestEndpoint("lab", "REPORT", "DISPATCH", "RECEIPT")
		f.registerTestEndpoint("meter", "REPORT")
		if got := f.get("nodes/" + f.server + "/routes"); at(items(got["items"])[0], "routes") == nil || !strings.Contains(encode(got), "SSH") {
			t.Fatal(got)
		}
		if got := f.get("nodes/" + f.a + "/routes"); !strings.Contains(encode(got), "socket-A") || !strings.Contains(encode(got), "https:direct") {
			t.Fatal(got)
		}
		old := f.previewAction(f.whole())
		routes := controlChannels("lab", "01")
		path := "nodes/" + f.a + "/routes"
		bad := func(node, key string, status int, inputs ...routeSpec) {
			t.Helper()
			f.api("POST", "nodes/"+node+"/routes/preview", f.routeInput(node, key, inputs...), status)
		}
		bad(f.a, "power.offAfter", 400, routes...)
		bad(f.a, "power.set", 400, routes[0])
		bad(f.a, "power.set", 400, routes[0], routes[0])
		bad(f.a, "power.set", 409, controlChannels("meter", "abc")...)
		bad(f.a, "power.set", 409, controlChannels("unknown", "abc")...)
		bad(f.server, "server.exec", 400, routes...)
		routes[0].Fields = map[string]string{"on": "run()"}
		bad(f.a, "power.set", 400, routes...)
		routes[0].Fields = map[string]string{"on": "state"}
		o := f.routeInput(f.a, "power.set", routes...)
		f.api("PUT", path, o, 409)
		before := obj(f.api("POST", path+"/preview", o, 200))
		if before["revokedIdentities"] != float64(1) {
			t.Fatal(before)
		}
		o["stamp"] = before["stamp"]
		f.put(t, "update node_endpoints set revision=revision+1 where id='lab'")
		f.api("PUT", path, o, 409)
		saved := f.bindChannels(f.a, "power.set", routes...)
		if v := obj(items(saved["items"])[0]); v["ready"] != true || v["legacy"] != false {
			t.Fatal(saved)
		}
		f.verifyIdentity(f.ga, "RECEIPT", "")
		f.verifyIdentity(f.gb, "RECEIPT", f.b)
		f.api("POST", nodeExecutePath, confirmAction(old), 409)
		f.previewAction(f.whole())
		bad(f.b, "power.set", 409, routes...)
		f.bindChannels(f.b, "power.set", controlChannels("lab", "02")...)
		f.count(t, "node_channel_routes where node_id=? and external_id='01'", 2, f.a)
		f.count(t, "node_channel_routes where node_id=? and external_id='02'", 2, f.b)
		f.put(t, "update node_endpoints set status='DISABLED',revision=revision+1 where id='lab'")
		f.api("POST", nodePreviewPath, f.whole(), 409)
		f.count(t, "tasks", 0)
		f.put(t, "update node_endpoints set status='ACTIVE',revision=revision+1 where id='lab'")

		action := nodeActionDef("lamp.set", nodeOnField())
		delete(action, "adapter")
		action["policy"] = object{"timeoutSeconds": 20, "receipt": "REQUIRED", "retry": "NEVER", "approval": "NONE", "automation": true}
		created := f.create("node-capabilities", action)
		if created["adapter"] != "INSTANCE" || at(created, "policy", "automation") != true {
			t.Fatal(created)
		}
		f.create("node-types", object{"id": "light", "name": "灯具", "categoryId": "iot", "state": "PUBLISHED", "defaults": []object{nodeRef("lamp.set"), nodeRef("climate.report")}})
		light := f.device("light", "照明")
		f.bindChannels(light, "lamp.set", controlChannels("lab", "03")...)
		f.bindChannels(light, "climate.report", routeSpec{"REPORT", "meter", "sensor", map[string]string{"temperature": "temp"}})
		f.count(t, "node_channel_routes where node_id=? and endpoint_id='meter'", 1, light)
		bad(light, "climate.report", 400, routeSpec{"REPORT", "meter", "sensor", map[string]string{"temperature": "humidity"}})
		a := actionInput(object{"nodeId": light}, "lamp.set", object{"on": true})
		a["policy"] = object{"receiptTimeoutSeconds": 21}
		f.api("POST", nodePreviewPath, a, 400)
		a["policy"] = object{"receiptTimeoutSeconds": 20}
		f.previewAction(a)
		action["version"] = 2
		f.create("node-capabilities", action)
		obj(a["capability"])["version"] = 2
		f.api("POST", nodePreviewPath, a, 409)
		f.count(t, "node_channel_routes where node_id=? and capability_version=2", 0, light)
		action["version"] = 3
		action["policy"] = object{"retry": "AUTOMATIC"}
		f.api("POST", "node-capabilities", action, 400)
	})
}
