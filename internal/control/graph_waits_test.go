package control

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

func waitGraph(kind string, settings object) object {
	nodes := []any{
		graphStep("start", "START", object{"start": object{"scheduling": object{"mode": "PARALLEL", "timeoutSeconds": 600}}}),
		graphStep("gate", kind, settings), graphStep("end", "END"),
	}
	edges := []any{edge("start", "gate")}
	for _, b := range flowsteps.Outlets(kind) {
		id := strings.TrimPrefix(b, "CASE:")
		nodes = append(nodes, graphStep(id, "LOG", object{"message": id}))
		edges = append(edges, edge("gate", id, b), edge(id, "end"))
	}
	return graphCanvas(nodes, edges, []any{graphEnd("start", "end")})
}
func graphWait(run object) object { return findObject(items(run["nodes"]), "nodeId", "gate") }
func decisionOf(run object) any   { return at(graphWait(run), "output", "decision") }
func TestConfirmControl(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newGraphFixture(t, driver, location)
		f.publish(waitGraph("CONFIRM", object{"confirmation": object{"prompt": "现场已核对？", "role": "ADMIN", "timeoutSeconds": 120, "userIds": []any{"u"}}}))
		path := func(run object) string { return "/runs/" + field(run, "id") + "/nodes/gate/confirm" }
		decide := func(run object, decision string) object {
			return object{"expectedScopeHash": at(graphWait(run), "output", "scopeHash"), "decision": decision, "reason": "现场已核对"}
		}
		first := f.run("start", "first", nil)
		if first["status"] != "WAITING" || graphWait(first)["canConfirm"] != true {
			t.Fatal(first)
		}
		id := field(first, "id")
		if f.advance(id)["status"] != "WAITING" {
			t.Fatal("restart lost wait")
		}
		f.request("POST", "/runs/"+id+"/nodes/gate/decision", object{"decision": "APPROVE"}, 404)
		f.put(t, "update users set role='OPERATOR' where id='u'")
		f.request("POST", path(first), decide(first, "CONFIRM"), 403)
		f.put(t, "update users set role='ADMIN' where id='u'")
		bad := decide(first, "CONFIRM")
		bad["reason"] = "api_key=secret"
		f.request("POST", path(first), bad, 400)
		bad = decide(first, "CONFIRM")
		bad["expectedScopeHash"] = strings.Repeat("1", 64)
		f.request("POST", path(first), bad, 409)
		raced := make(chan *httptest.ResponseRecorder, 1)
		go func() { raced <- f.call(t, "POST", f.base+path(first), decide(first, "CONFIRM"), nil) }()
		a, b := f.call(t, "POST", f.base+path(first), decide(first, "REJECT"), nil), <-raced
		if !(a.Code == 201 && b.Code == 409 || b.Code == 201 && a.Code == 409) {
			t.Fatalf("%s / %s", a.Body.String(), b.Body.String())
		}
		f.count(t, "audit_logs where resource_id=? and action='execution-flow.confirmation'", 1, id)
		f.count(t, "execution_node_runs where run_id=? and node_type='LOG' and status='SUCCESS'", 1, id)
		for _, v := range []string{"CONFIRM", "REJECT", "CANCEL", "TIMEOUT"} {
			run := f.run("start", v, nil)
			if v == "TIMEOUT" {
				// Expire a real waiting point without changing the signed scope.
				f.put(t, "update execution_flow_runs set execution_admitted_at=execution_admitted_at-601000 where id=?", run["id"])
				f.request("POST", path(run), decide(run, "CONFIRM"), 409)
				if next := f.advance(field(run, "id")); next["status"] != "TIMED_OUT" {
					t.Fatal(next)
				}
				continue
			}
			out := f.request("POST", path(run), decide(run, v), 201)
			if decisionOf(out) != v || at(findObject(items(out["nodes"]), "nodeId", v), "status") != "SUCCESS" {
				t.Fatal(out)
			}
			f.request("POST", path(run), decide(run, v), 409)
		}
		stop := f.run("start", "stop", nil)
		f.request("POST", "/runs/"+field(stop, "id")+"/cancel", object{}, 201)
		f.request("POST", path(stop), decide(stop, "CONFIRM"), 409)
		f.count(t, "execution_node_runs where run_id=? and node_type='LOG' and status='SUCCESS'", 0, stop["id"])
	})
}
func TestIterationControl(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newGraphFixture(t, driver, location)
		config := object{"probe": object{"type": "TEST_READING", "stepVersion": 1}, "maxAttempts": 3, "intervalSeconds": 60, "op": "GTE", "value": "30", "key": "value"}
		def := waitGraph("ITERATE", object{"iteration": config})
		for _, limit := range []int{0, 21} {
			config["maxAttempts"] = limit
			f.request("POST", "/validate", object{"definition": def}, 400)
		}
		delete(config, "maxAttempts")
		f.request("POST", "/validate", object{"definition": def}, 400)
		config["maxAttempts"] = 3
		probe := config["probe"]
		for _, kind := range []string{"CHECK", "SHELL", "ITERATE", "CONFIRM"} {
			config["probe"] = object{"type": kind}
			if len(items(f.request("POST", "/validate", object{"definition": def}, 201)["issues"])) == 0 {
				t.Fatal(kind)
			}
		}
		config["probe"] = probe
		cycle := waitGraph("ITERATE", object{"iteration": config})
		obj(cycle["canvas"])["edges"] = append(items(at(cycle, "canvas", "edges")), edge("MET", "gate"))
		if len(items(f.request("POST", "/validate", object{"definition": cycle}, 201)["issues"])) == 0 {
			t.Fatal("cycle")
		}
		f.publish(def)
		sample := func(v float64) { simulatedReading.Store(&object{"quality": "GOOD", "value": v}) }
		advance := func(id string, attempt int) object {
			t.Helper()
			f.put(t, "update execution_node_runs set output_json=replace(output_json,?,?) where run_id=? and node_id='gate'", fmt.Sprintf("%.0f", at(graphWait(f.request("GET", "/runs/"+id, nil, 200)), "output", "wakeAt")), "1", id)
			next := f.advance(id)
			if at(graphWait(next), "output", "attempts") != float64(attempt) {
				t.Fatal(next)
			}
			return next
		}
		sample(20)
		r := f.run("start", "succeed", nil)
		id := field(r, "id")
		if r["status"] != "WAITING" {
			t.Fatal(r)
		}
		sample(31)
		if at(graphWait(f.advance(id)), "output", "attempts") != 1.0 {
			t.Fatal("round repeated before due")
		}
		r = advance(id, 2)
		if r["status"] != "SUCCESS" || at(graphWait(r), "output", "matched") != true || at(findObject(items(r["nodes"]), "nodeId", "MET"), "status") != "SUCCESS" {
			t.Fatal(r)
		}
		sample(20)
		id = field(f.run("start", "exhaust", nil), "id")
		advance(id, 2)
		r = advance(id, 3)
		if at(findObject(items(r["nodes"]), "nodeId", "EXHAUSTED"), "status") != "SUCCESS" {
			t.Fatal(r)
		}
		id = field(f.run("start", "stop", nil), "id")
		f.request("POST", "/runs/"+id+"/cancel", object{}, 201)
		sample(31)
		r = f.advance(id)
		if r["status"] != "CANCELLED" || at(graphWait(r), "output", "attempts") != 1.0 {
			t.Fatal(r)
		}
		f.count(t, "tasks", 0)
	})
}
