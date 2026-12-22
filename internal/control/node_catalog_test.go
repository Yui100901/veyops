package control

import (
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"maps"
	"strings"
	"testing"
)

type nodeFixture struct {
	*ruleFixture
	t *testing.T
}

func newNodeFixture(t *testing.T, driver, location string) *nodeFixture {
	t.Helper()
	fixture := newRuleFixture(t, driver, location)
	router := chi.NewRouter()
	modules, e := Modules("*")
	if e != nil {
		t.Fatal(e)
	}
	fixture.q.api.Register(router, modules, "test")
	fixture.router = router
	return &nodeFixture{fixture, t}
}
func (f *nodeFixture) api(method, path string, body object, status int) any {
	f.t.Helper()
	w := f.call(f.t, method, path, body, nil)
	var envelope object
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &envelope) != nil {
		f.t.Fatalf("%s %s HTTP %d want %d: %s", method, path, w.Code, status, w.Body)
	}
	if status >= 400 {
		return envelope["error"]
	}
	return envelope["data"]
}
func (f *nodeFixture) get(path string) object { f.t.Helper(); return obj(f.api("GET", path, nil, 200)) }
func (f *nodeFixture) create(path string, o object) object {
	f.t.Helper()
	return obj(f.api("POST", path, o, 201))
}
func (f *nodeFixture) patch(path string, o object) object {
	f.t.Helper()
	return obj(f.api("PATCH", path, o, 200))
}

func nodeActionDef(id string, fields ...object) object {
	return object{"id": id, "name": id, "direction": "ACTION", "adapter": "GATEWAY", "permission": "OPERATOR", "state": "PUBLISHED", "batch": true, "fields": append([]object{}, fields...)}
}
func nodeOnField() object {
	return object{"key": "on", "type": "boolean", "label": "通电", "required": true}
}
func nodeRef(id string) object { return object{"id": id, "version": 1} }
func climateDef() object {
	return object{"id": "climate.report", "name": "温湿度", "state": "PUBLISHED", "direction": "REPORT", "adapter": "HTTPS", "permission": "DEVICE", "fields": []object{
		{"key": "temperature", "type": "number", "label": "温度", "unit": "°C", "required": true},
		{"key": "humidity", "type": "number", "label": "湿度", "unit": "%", "min": 0, "max": 100, "required": true},
	}}
}
func (f *nodeFixture) seedDefinitions() {
	f.t.Helper()
	f.create("node-capabilities", nodeActionDef("power.set", nodeOnField()))
	f.create("node-capabilities", nodeActionDef("power.offAfter", object{"key": "minutes", "label": "等待分钟", "type": "integer", "min": 1, "max": 60, "required": true, "unit": "分钟"}))
	f.create("node-capabilities", climateDef())
	f.create("node-types", object{"id": "plug", "name": "智能插座", "categoryId": "iot", "state": "PUBLISHED", "defaults": []object{nodeRef("power.set")}, "fields": []object{{"key": "model", "label": "型号", "type": "enum", "options": []string{"A", "B"}, "default": "A"}}})
	f.create("node-types", object{"id": "sensor", "name": "温湿度计", "categoryId": "iot", "state": "PUBLISHED", "defaults": []object{nodeRef("climate.report")}, "summary": []object{{"id": "climate.report", "key": "temperature"}, {"id": "climate.report", "key": "humidity"}}})
}

func TestNodeDefinitions(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		if v := f.get("node-types/server/1"); v["builtin"] != true || v["categoryId"] != "compute" || at(items(v["defaults"])[0], "id") != "server.exec" {
			t.Fatal(v)
		}
		f.seedDefinitions()
		f.put(t, "insert into nodes(id,type_id,type_version,name,created_at,updated_at) values('original','plug',1,'原实例',0,0)")
		f.put(t, "insert into node_bindings(node_id,capability_id,capability_version) values('original','power.set',1)")
		draft := nodeActionDef("draft", object{"key": "minutes", "label": "分钟", "type": "integer", "min": 5, "max": 10})
		draft["state"] = "DRAFT"
		f.create("node-capabilities", draft)
		f.api("PATCH", "node-capabilities/draft/1", object{"expectedRevision": 1, "batch": nil}, 400)
		replaced := f.patch("node-capabilities/draft/1", object{"expectedRevision": 1, "fields": []object{nodeOnField()}})
		if field(obj(items(replaced["fields"])[0]), "key") != "on" || at(items(replaced["fields"])[0], "min") != nil {
			t.Fatal(replaced)
		}
		f.api("DELETE", "node-capabilities/draft/1", nil, 200)
		f.create("node-categories", object{"id": "alerts", "name": "通知"})
		f.create("node-types", object{"id": "speaker", "name": "播报对象", "categoryId": "alerts", "state": "PUBLISHED", "defaults": []object{nodeRef("power.set")}})
		f.api("DELETE", "node-categories/alerts", nil, 409)
		f.api("DELETE", "node-types/server/1", nil, 403)
		f.api("PATCH", "node-capabilities/server.exec/1", object{"expectedRevision": 1, "state": "DISABLED"}, 403)
		f.api("POST", "node-types", object{"id": "other", "name": "另一类型", "categoryId": "iot", "defaults": []object{nodeRef("server.exec")}}, 400)
		f.api("POST", "node-types", object{"id": "server", "version": 2, "name": "自定义", "categoryId": "iot"}, 400)
		f.api("POST", "node-capabilities", nodeActionDef("server.exec"), 400)
		f.api("POST", "node-capabilities", nodeActionDef("power.set"), 409)
		for _, bad := range []object{{"adapter": "SSH"}, {"direction": "REPORT"}, {"permission": "DEVICE"}, {"plugin": "script"}, {"result": []object{{"type": "credential", "key": "id", "label": "凭据"}}}} {
			c := nodeActionDef("other")
			maps.Copy(c, bad)
			f.api("POST", "node-capabilities", c, 400)
		}
		c := climateDef()
		c["batch"] = true
		f.api("POST", "node-capabilities", c, 400)
		f.api("POST", "node-capabilities", nodeActionDef("bad", nodeOnField(), nodeOnField()), 400)
		for _, bad := range []object{{"min": 101, "max": 100}, {"min": 0.5}, {"max": 5, "default": 6}, {"extra": "no"}, {"type": "enum", "options": []string{"A", "A"}}, {"type": "boolean", "default": "false"}, {"type": "text", "unit": "kWh"}} {
			field := object{"key": "value", "type": "integer", "label": "值"}
			maps.Copy(field, bad)
			f.api("POST", "node-capabilities", nodeActionDef("bad", field), 400)
		}
		f.api("POST", "node-types", object{"id": "bad", "name": "bad", "categoryId": "iot", "summary": []object{{"id": "power.set", "key": "on"}}}, 400)
		f.api("DELETE", "node-capabilities/power.set/1", nil, 409)
		refs := items(f.api("GET", "node-capabilities/power.set/1/references", nil, 200))
		if len(refs) != 3 || at(refs[0], "id") != "original" || at(refs[1], "id") != "plug" || at(refs[2], "id") != "speaker" {
			t.Fatalf("missing template or instance references: %v", refs)
		}
		f.api("PATCH", "node-capabilities/power.set/1", object{"expectedRevision": 1, "batch": false}, 409)
		v2 := nodeActionDef("power.set", nodeOnField())
		v2["version"] = 2
		v2["state"] = "DRAFT"
		f.create("node-capabilities", v2)
		f.api("POST", "node-types", object{"id": "plug", "version": 2, "defaults": []object{{"id": "power.set", "version": 2}}}, 400)
		f.patch("node-capabilities/power.set/2", object{"expectedRevision": 1, "batch": false, "state": "PUBLISHED"})
		f.create("node-types", object{"id": "plug", "version": 2, "state": "PUBLISHED", "defaults": []object{{"id": "power.set", "version": 2}}})
		if v := f.get("node-types/plug/1"); at(items(v["defaults"])[0], "version") != float64(1) {
			t.Fatal(v)
		}
		f.patch("node-types/plug", object{"expectedRevision": 1, "categoryId": "business"})
		f.api("PATCH", "node-types/plug", object{"expectedRevision": 1, "categoryId": "iot"}, 409)
		f.patch("node-types/plug/2", object{"expectedRevision": 1, "state": "DISABLED"})
		if v := f.get("node-types/plug/2"); v["categoryId"] != "business" || v["id"] != "plug" || v["state"] != "DISABLED" {
			t.Fatal(v)
		}
		f.count(t, "nodes n join node_bindings b on n.id=b.node_id where n.id='original' and n.type_id='plug' and n.type_version=1 and b.capability_id='power.set' and b.capability_version=1", 1)
		f.api("DELETE", "node-types/plug/1", nil, 409)
		f.api("DELETE", "node-types/plug/2", nil, 200)
		f.api("DELETE", "node-capabilities/power.set/2", nil, 200)
		f.count(t, "node_types where id='bad' or id='other'", 0)
		f.put(t, "update users set role='OPERATOR' where id='u'")
		for _, p := range []string{"node-categories", "node-types", "node-capabilities"} {
			if len(items(f.api("GET", p, nil, 200))) == 0 {
				t.Fatal(p)
			}
			f.api("POST", p, object{}, 403)
		}
		f.api("GET", "node-types/plug/1/references", nil, 403)
		if w := f.call(t, "GET", "node-types", nil, map[string]string{}); w.Code != 401 || strings.Contains(w.Body.String(), "plug") {
			t.Fatal(w)
		}
	})
}

func TestNodeAmbiguousJSON(t *testing.T) {
	for _, s := range []string{`{"id":"abc","id":"other"}`, `{"fields":[{"key":"on","Key":"off"}]}`, `{"fields":[null]}`} {
		q := request{raw: []byte(s)}
		if _, err := q.nodeBody("id", "fields"); err == nil {
			t.Fatal(s)
		}
	}
}
