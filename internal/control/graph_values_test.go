package control

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

var simulatedReading atomic.Pointer[object]

func init() {
	flowsteps.RegisterPure(flowsteps.Descriptor{Provider: "flows", Type: "TEST_READING", Label: "温度", Version: 1, Outputs: []flowsteps.Field{{Key: "value", Type: "NUMBER"}, {Key: "quality", Type: "TEXT", Required: true}}}, func(object) (object, error) {
		sample := simulatedReading.Load()
		if sample == nil {
			return nil, fmt.Errorf("unavailable")
		}
		return object{"value": (*sample)["value"], "quality": (*sample)["quality"]}, nil
	})
}
func refValue(as, from, key, kind, mode string, step ...string) object {
	r := object{"as": as, "from": from, "key": key, "type": kind, "onMissing": mode}
	if len(step) > 0 {
		r["nodeId"] = step[0]
	}
	return r
}
func conditionCases() object {
	return object{"cases": []any{object{"id": "hot", "op": "GT", "value": "30"}, object{"id": "absent", "op": "QUALITY", "value": "MISSING"}, object{"id": "old", "op": "QUALITY", "value": "STALE"}}}
}
func readingGraph() object {
	return graphCanvas([]any{
		graphStep("start", "START", object{"start": object{"parameters": []any{object{"key": "LIMIT", "kind": "NUMBER", "defaultValue": 3.5}}}}),
		graphStep("read", "TEST_READING"),
		graphStep("route", "CONDITION", object{"reads": []any{refValue("value", "STEP", "value", "NUMBER", "ROUTE", "read")}, "branch": conditionCases()}),
		graphStep("hot", "DELAY", object{"delaySeconds": 30}),
		graphStep("absent", "LOG", object{"message": "missing"}),
		graphStep("old", "LOG", object{"message": "stale"}),
		graphStep("normal", "LOG", object{"message": "ok", "reads": []any{refValue("site", "PROJECT", "SITE", "TEXT", "FAIL")}}),
		graphStep("end", "END", object{"reads": []any{refValue("temperature", "STEP", "value", "NUMBER", "OMIT", "read"), refValue("limit", "PARAMETER", "LIMIT", "NUMBER", "FAIL"), refValue("manual", "EVENT", "kind", "TEXT", "OMIT"), refValue("project", "SYSTEM", "VEYOPS_PROJECT_SLUG", "TEXT", "FAIL")}}),
	}, []any{edge("start", "read"), edge("read", "route"), edge("route", "hot", "CASE:hot"), edge("route", "absent", "CASE:absent"), edge("route", "old", "CASE:old"), edge("route", "normal", "DEFAULT"),
		edge("hot", "end"), edge("absent", "end"), edge("old", "end"), edge("normal", "end")}, []any{graphEnd("start", "end")})
}
func TestRuntimeReads(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newGraphFixture(t, driver, location)
		f.put(t, "insert into project_variables(id,project_id,key,value_text,is_secret) values('pv',?,'SITE','north',0)", f.project)
		def := readingGraph()
		f.publish(def)
		sample := func(quality string, value float64) {
			v := object{"quality": quality, "value": value}
			simulatedReading.Store(&v)
		}
		sample("GOOD", 32.5)
		preview := f.request("POST", "/flows/start/preview", object{"version": 2}, 201)
		if len(items(at(preview, "simplified", "pendingInputs"))) < 1 {
			t.Fatal("no pending reads")
		}
		for _, e := range items(preview["routing"]) {
			if at(e, "from") == "route" && at(e, "status") != "POSSIBLE" {
				t.Fatal(e)
			}
		}
		first := f.run("start", "hot", object{"parameters": object{"input:LIMIT": 0}})
		if first["status"] != "WAITING" {
			t.Fatal(first)
		}
		check := func(run object, match string, v any) {
			t.Helper()
			n := findObject(items(run["nodes"]), "nodeId", "route")
			if run["status"] != "SUCCESS" || at(n, "output", "branchId") != match || at(run, "outputs", "temperature") != v || at(n, "readEvidence", "value", "value") != v || at(run, "outputs", "project") != "trigger-test" {
				t.Fatalf("match=%s run=%s", match, encode(run))
			}
		}
		sample("GOOD", 26)
		f.put(t, "update execution_node_runs set started_at=started_at-31000 where run_id=? and node_id='hot'", first["id"])
		resumed := f.advance(field(first, "id"))
		check(resumed, "CASE:hot", 32.5)
		if at(resumed, "outputs", "limit") != 0.0 {
			t.Fatal(resumed)
		}
		if at(findObject(items(resumed["nodes"]), "nodeId", "normal"), "status") != "SKIPPED" {
			t.Fatal("branch drifted")
		}
		normal := f.run("start", "normal", nil)
		check(normal, "DEFAULT", 26.0)
		if !strings.Contains(field(findObject(items(normal["nodes"]), "nodeId", "normal"), "log"), "site=north") {
			t.Fatal("missing project value")
		}
		for _, e := range []struct{ q, match string }{{"MISSING", "CASE:absent"}, {"STALE", "CASE:old"}} {
			sample(e.q, 99)
			run := f.run("start", e.q, nil)
			check(run, e.match, nil)
			if at(findObject(items(run["nodes"]), "nodeId", "route"), "readEvidence", "value", "quality") != e.q {
				t.Fatal(run)
			}
		}
		sample("FAILED", 0)
		if r := f.run("start", "failed", nil); r["status"] != "FAILED" {
			t.Fatal("unhandled quality was allowed", r)
		}
		f.put(t, "update project_variables set value_text='password=never-log' where id='pv'")
		bad := f.call(t, "POST", f.base+"/flows/start/preview", object{"version": 2}, nil)
		if bad.Code != 400 || strings.Contains(bad.Body.String(), "never-log") {
			t.Fatal(bad.Body.String())
		}
	})
}
func TestReadValidation(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newGraphFixture(t, driver, location)
		validate := func(def object, id string) {
			t.Helper()
			issues := items(f.request("POST", "/validate", object{"definition": def}, 201)["issues"])
			if len(issues) == 0 || at(issues[0], "nodeId") != id {
				t.Fatalf("expected %s got %v", id, issues)
			}
		}
		for _, r := range []object{
			refValue("value", "STEP", "value", "TEXT", "ROUTE", "read"),
			refValue("value", "STEP", "value", "NUMBER", "ROUTE", "normal"),
			refValue("value", "STEP", "value", "NUMBER", "OMIT", "read"),
			refValue("value", "PROJECT", "API_SECRET", "TEXT", "ROUTE"),
			refValue("VEYOPS_PROJECT_ID", "STEP", "value", "NUMBER", "ROUTE", "read"),
		} {
			def := readingGraph()
			findObject(items(at(def, "canvas", "nodes")), "id", "route")["reads"] = []any{r}
			validate(def, "route")
		}
		def := noTargetGraph()
		nodes := items(at(def, "canvas", "nodes"))
		findObject(nodes, "id", "log")["reads"] = []any{refValue("deadline", "STEP", "wakeAt", "NUMBER", "FAIL", "pause")}
		validate(def, "log")
	})
}

func TestSelectedOutputAndTrustedEvent(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newGraphFixture(t, driver, location)
		def := graphCanvas([]any{graphStep("start", "START"), graphStep("source", "CONDITION", object{
			"reads":  []any{refValue("value", "EVENT", "kind", "TEXT", "ROUTE")},
			"branch": object{"cases": []any{object{"id": "manual", "op": "QUALITY", "value": "MISSING"}, object{"id": "trigger", "value": "API"}}},
		}),
			graphStep("manual", "BOOLEAN_VALUE", object{"settings": object{"value": false}}), graphStep("trigger", "NUMBER_VALUE", object{"settings": object{"value": 0}}), graphStep("unknown", "LOG", object{"message": "other"}),
			graphStep("end", "END", object{"reads": []any{
				refValue("flag", "STEP", "value", "BOOLEAN", "OMIT", "manual"), refValue("quantity", "STEP", "value", "NUMBER", "OMIT", "trigger"),
			}}),
		}, []any{edge("start", "source"), edge("source", "manual", "CASE:manual"), edge("source", "trigger", "CASE:trigger"), edge("source", "unknown", "DEFAULT"), edge("manual", "end"), edge("trigger", "end"), edge("unknown", "end")}, []any{graphEnd("start", "end")})
		f.publish(def)
		result := f.run("start", "manual", nil)
		if at(result, "outputs", "flag") != false || at(result, "outputs", "quantity") != nil || at(findObject(items(result["nodes"]), "nodeId", "end"), "readEvidence", "quantity", "quality") != "SKIPPED" {
			t.Fatal(result)
		}
		r := f.request("POST", "/triggers", object{"kind": "API", "flowId": "start", "enabled": true, "name": "API"}, 201)
		e := f.request("POST", "/triggers/"+field(r, "id")+"/invoke", object{"eventId": "temperature"}, 202)
		result = f.advance(field(e, "runId"))
		if at(result, "outputs", "quantity") != 0.0 || at(result, "outputs", "flag") != nil {
			t.Fatal(result)
		}
	})
}
