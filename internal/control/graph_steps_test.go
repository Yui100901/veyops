package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/flowsteps"
	"github.com/Yui100901/veyops/internal/modules"
)

func init() {
	f := flowsteps.Field{Key: "value", Label: "数值", Type: "NUMBER", Required: true}
	flowsteps.RegisterPure(flowsteps.Descriptor{Type: "TEST_DOUBLE", Label: "两倍", Version: 2, Provider: "flows", Inputs: []flowsteps.Field{f}, Outputs: []flowsteps.Field{f}}, func(s object) (object, error) {
		return object{"value": 2 * s["value"].(float64)}, nil
	})
}

type graphFixture struct {
	*ruleFixture
	t *testing.T
}

func newGraphFixture(t *testing.T, driver, location string) *graphFixture {
	f := newRuleFixture(t, driver, location)
	f.base = strings.TrimSuffix(f.base, "/triggers")
	return &graphFixture{f, t}
}
func (f *graphFixture) request(method, path string, b object, status int) object {
	f.t.Helper()
	return ruleResponse(f.t, f.call(f.t, method, f.base+path, b, nil), status)
}
func (f *graphFixture) publish(def object) {
	f.t.Helper()
	f.request("PUT", "/draft", object{"definition": def, "expectedRevision": 1}, 200)
	if issues := items(f.request("POST", "/validate", object{"definition": def}, 201)["issues"]); len(issues) > 0 {
		f.t.Fatal(issues)
	}
	f.request("POST", "/publish", object{"expectedRevision": 2}, 201)
}
func (f *graphFixture) run(flow, key string, inputs object) object {
	f.t.Helper()
	path := "/flows/" + flow + "/"
	req := object{"version": 2}
	if inputs != nil {
		req["inputs"] = inputs
	}
	plan := f.request("POST", path+"preview", req, 201)
	req["idempotencyKey"] = key
	req["expectedConfigurationHash"] = plan["configurationHash"]
	return f.request("POST", path+"run", req, 201)
}
func graphCanvas(nodes, edges, ends []any) object {
	return object{"canvas": object{"model": "FLOW_V2", "templates": []any{}, "nodes": nodes, "edges": edges, "endpoints": ends}, "flows": []any{}}
}
func edge(from, to string, when ...string) object {
	e := object{"from": from, "to": to}
	if len(when) > 0 {
		e["when"] = when[0]
	}
	return e
}
func TestRegisteredSteps(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newGraphFixture(t, driver, location)
		catalog := f.request("GET", "/catalog", nil, 200)
		if at(findObject(items(catalog["steps"]), "type", "TEST_DOUBLE"), "editor") != "FIELDS" {
			t.Fatal("test step not editable")
		}
		config := object{"execution": object{"serverIds": []string{f.server}}}
		double := object{"id": "double", "type": "TEST_DOUBLE", "name": "两倍", "stepVersion": 2, "settings": object{"value": 16.25}}
		def := graphCanvas([]any{object{"id": "first", "type": "START", "name": "计算", "start": config}, double, object{"id": "done", "type": "END", "name": "输出"},
			object{"id": "build", "type": "START", "name": "构建", "start": config}, object{"id": "compile", "type": "BUILD", "name": "构建命令", "build": object{"buildCommand": "true"}}, object{"id": "finish", "type": "END", "name": "构建结束"}},
			[]any{edge("first", "double"), edge("double", "done"), edge("build", "compile"), edge("compile", "finish")}, []any{object{"startId": "first", "endId": "done"}, object{"startId": "build", "endId": "finish"}})
		double["stepVersion"] = 1
		issues := items(f.request("POST", "/validate", object{"definition": def}, 201)["issues"])
		if len(issues) == 0 || at(issues[0], "nodeId") != "double" || at(issues[0], "fieldId") != "stepVersion" {
			t.Fatal(issues)
		}
		double["stepVersion"] = 2
		f.publish(def)
		stored := f.request("GET", "/versions/2", nil, 200)["definition"]
		plan, err := modules.Resolve("core,access,resources,projects,flows,nodes,credentials,servers")
		if err != nil {
			t.Fatal(err)
		}
		f.q.api.Plan = plan
		bad := f.call(t, "POST", f.base+"/flows/build/preview", object{"version": 2}, nil)
		if bad.Code != 400 || !strings.Contains(bad.Body.String(), "compile") || !strings.Contains(bad.Body.String(), "delivery") {
			t.Fatal(bad.Body.String())
		}
		f.request("PUT", "/draft", object{"definition": def, "expectedRevision": 2}, 400)
		run := f.run("first", "double", nil)
		if run["status"] != "SUCCESS" {
			t.Fatal(run)
		}
		history := f.request("GET", "/runs/"+field(run, "id"), nil, 200)
		if at(findObject(items(history["nodes"]), "nodeId", "double"), "output", "value") != 32.5 {
			t.Fatal(history)
		}
		f.q.api.Plan = nil
		f.q.api.GraphRunner = f.q.api.graphRunner()
		f.request("POST", "/flows/build/preview", object{"version": 2}, 201)
		if encode(f.request("GET", "/versions/2", nil, 200)["definition"]) != encode(stored) {
			t.Fatal("publication was changed")
		}
		raw := strings.Replace(encode(stored), `"stepVersion":2`, `"stepVersion":8`, -1)
		f.put(t, "update execution_graph_versions set definition_json=? where graph_id=? and version=2", raw, f.project)
		bad = f.call(t, "POST", f.base+"/flows/first/preview", object{"version": 2}, nil)
		if bad.Code != 400 || !strings.Contains(bad.Body.String(), "double") || !strings.Contains(bad.Body.String(), "v8") {
			t.Fatal(bad.Body.String())
		}
		f.count(t, "execution_flow_runs", 1)
	})
}
