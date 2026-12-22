package control

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/modules"
	"github.com/go-chi/chi/v5"
)

func (f *nodeFixture) installModules() {
	f.t.Helper()
	p, e := modules.Resolve("")
	if e != nil {
		f.t.Fatal(e)
	}
	f.q.api.Plan = p
	r := chi.NewRouter()
	f.q.api.Register(r, nil, "test")
	f.router = r
}
func (f *nodeFixture) modulePreview(id, action string) object {
	f.t.Helper()
	return obj(f.api("POST", "modules/preflight", object{"module": id, "action": action}, 200))
}
func moduleConfirmation(p object) object {
	return object{"module": p["module"], "action": p["action"], "token": p["token"], "expectedRevision": p["revision"], "affected": p["affected"], "reason": "例行检查", "timeoutSeconds": 10}
}
func (f *nodeFixture) settleModule(phase string) {
	f.t.Helper()
	for range 12 {
		c, err := f.q.latestModuleChange()
		if err != nil {
			f.t.Fatal(err)
		}
		if !c.busy() {
			if c.Phase != phase {
				f.t.Fatalf("%s, expected %s: %s", c.Phase, phase, c.Problem)
			}
			return
		}
		if err = f.q.advanceModule(c, nil); err != nil {
			f.t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	f.t.Fatal("did not settle", f.get("modules/manage"))
}
func TestModuleApprovalAndRestore(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.installModules()
		p := f.q.api.Plan
		for _, id := range []string{"core", "access", "unknown"} {
			f.api("POST", "modules/preflight", object{"module": id, "action": "DISABLE"}, 409)
		}
		a := f.modulePreview("flows", "DISABLE")
		if !slices.Equal(items(a["affected"]), []any{"delivery", "flows"}) {
			t.Fatal(a)
		}
		ack := moduleConfirmation(a)
		ack["affected"] = []string{"flows"}
		f.api("POST", "modules/apply", ack, 409)
		f.count(t, "module_changes", 0)
		f.put(t, "insert into execution_graph_triggers(id,project_id,flow_id,version,name,kind,config_json,enabled,created_by,created_at,updated_at,next_at) values('timer',?,'start',1,'夜间计划','CRON','{}',1,'u',0,0,100)", f.project)
		f.api("POST", "modules/apply", moduleConfirmation(a), 409)
		if !p.Has("flows") {
			t.Fatal("stale change applied")
		}
		f.count(t, "execution_graph_triggers where enabled=1", 1)
		b := f.modulePreview("flows", "DISABLE")
		if at(b, "counts", "TRIGGER") != float64(1) {
			t.Fatal(b)
		}
		f.put(t, "update users set role='VIEWER' where id='u'")
		for _, path := range []string{"preflight", "apply", "manage"} {
			method := "POST"
			if path == "manage" {
				method = "GET"
			}
			if w := f.call(t, method, "modules/"+path, moduleConfirmation(b), nil); w.Code != 403 || strings.Contains(w.Body.String(), "夜间计划") {
				t.Fatal(w.Code, w.Body.String())
			}
		}
		f.put(t, "update users set role='ADMIN' where id='u'")
		f.api("POST", "modules/apply", moduleConfirmation(b), 200)
		f.api("POST", "modules/apply", moduleConfirmation(b), 409)
		if !p.Draining("flows") || p.Has("delivery") || !p.Has("monitor") || !p.Allows("timer", "SampleServices") {
			t.Fatal(p.Names())
		}
		f.api("GET", "service-monitors", nil, 200)
		f.api("GET", "projects/"+f.project+"/execution-graph", nil, 404)
		f.count(t, "execution_graph_triggers where enabled=0 and next_at is null", 1)
		restarted := New(f.q.api.Database, false)
		restarted.Plan, _ = modules.Resolve("core,access")
		if e := restarted.RestoreModules(t.Context()); e == nil {
			t.Fatal("drain bypassed by a new installation")
		}
		restarted.Plan, _ = modules.Resolve("")
		if e := restarted.RestoreModules(t.Context()); e != nil || !restarted.Plan.Draining("flows") {
			t.Fatal(e)
		}
		f.settleModule("DISABLED")
		f.api("POST", "modules/apply", moduleConfirmation(f.modulePreview("delivery", "ENABLE")), 200)
		f.settleModule("ENABLED")
		if !p.Has("delivery") || !p.Has("flows") || p.Revision() != 2 {
			t.Fatal(p.Names())
		}
		f.count(t, "execution_graph_triggers where enabled=1", 0)
		f.count(t, "audit_logs where action like 'module.%'", 4)
	})
}
func TestModuleSettlesWaitingGraph(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.installModules()
		g := f.graph()
		g.publish(waitGraph("CONFIRM", object{"confirmation": object{"prompt": "确认测试", "role": "ADMIN", "timeoutSeconds": 120, "userIds": []any{"u"}}}))
		run := g.run("start", "wait-before-drain", nil)
		if run["status"] != "WAITING" {
			t.Fatal(run)
		}
		preview := f.modulePreview("flows", "DISABLE")
		if at(preview, "counts", "RUN") != float64(1) {
			t.Fatal(preview)
		}
		f.api("POST", "modules/apply", moduleConfirmation(preview), 200)
		f.settleModule("DISABLED")
		f.count(t, "execution_flow_runs where id=? and status='CANCELLED'", 1, run["id"])
		f.api("POST", "modules/apply", moduleConfirmation(f.modulePreview("flows", "ENABLE")), 200)
		f.settleModule("ENABLED")
		f.count(t, "execution_graph_versions where graph_id=?", 2, f.project)
		f.count(t, "execution_flow_runs", 1)
		f.api("POST", g.base+"/runs/"+field(run, "id")+"/nodes/gate/confirm", object{"decision": "CONFIRM", "reason": "再次人工确认", "expectedScopeHash": at(graphWait(run), "output", "scopeHash")}, 409)
	})
}
func TestModulePausesWithoutEventReplay(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		f.installModules()
		g := f.graph()
		g.publish(eventGraph())
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		grant := f.observationGrant(f.s, "climate.report", "SUBSCRIBE", "temperature")
		condition := heatCondition()
		condition["durationSeconds"], condition["reentrySeconds"] = 0, 0
		path := grantsURL(f.project) + "/" + grant + "/property-rules"
		property := f.create(path, object{"enabled": true, "condition": condition})
		g.eventRule("", flowEventSpec{Name: "温度告警", Entry: "record", Version: 2, Grant: grant, Origin: "PROPERTY", Property: field(property, "id"), Topic: "property.triggered", TypeVersion: 1, Field: "temperature", Age: 120})
		f.devicePost("nodes/"+f.s+"/reports", token, climateMessage("high", now(), 33, 30), 200)
		f.count(t, "resource_event_deliveries where status='PENDING'", 1)
		preview := f.modulePreview("https", "DISABLE")
		for _, key := range []string{"PROPERTY_RULE", "SUBSCRIPTION", "PROJECT", "GRANT"} {
			if at(preview, "counts", key) != float64(1) {
				t.Fatal(key, preview)
			}
		}
		f.api("POST", "modules/apply", moduleConfirmation(preview), 200)
		f.settleModule("DISABLED")
		f.api("POST", "modules/apply", moduleConfirmation(f.modulePreview("https", "ENABLE")), 200)
		f.settleModule("ENABLED")
		f.count(t, "resource_event_deliveries where status='SUPPRESSED'", 1)
		f.count(t, "resource_event_consumers where enabled=0 and revision=2", 1)
		rules := items(f.get(path)["items"])
		if len(rules) != 1 || at(rules[0], "enabled") != false || at(rules[0], "revision") != float64(2) {
			t.Fatal("paused definition lost", rules)
		}
		if e := f.q.api.EventSweep(eventOwner)(t.Context(), now()+1000); e != nil {
			t.Fatal(e)
		}
		f.count(t, "execution_flow_runs", 0)
	})
}

func TestModuleReceiptOnlyDuringDrain(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		f.installModules()
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		stale := confirmAction(f.previewAction(powerAction(object{"nodeId": f.a})))
		calls := f.peer(func(object) string { return "ACCEPTED" })
		task := f.submitAction(powerAction(object{"nodeId": f.b}))
		op := f.op(task, f.b)
		stop := f.worker()
		defer stop()
		f.waitOperation(op, "ACCEPTED")
		p := f.modulePreview("https", "DISABLE")
		if p["waiting"] != float64(1) {
			t.Fatal(p)
		}
		f.api("POST", "modules/apply", moduleConfirmation(p), 200)
		path := "node-actions/" + op + "/receipt"
		f.devicePost("nodes/"+f.s+"/reports", token, climateMessage("blocked", now(), 20, 45), 404)
		f.devicePost(path, f.ga, f.callback(f.b, "SUCCESS"), 401)
		f.devicePost(path, f.gb, f.callback(f.b, "SUCCESS"), 200)
		f.settleModule("DISABLED")
		f.waitDeviceStatus(task, "SUCCESS")
		if calls.Load() != 1 {
			t.Fatal("resent", calls.Load())
		}
		f.devicePost(path, f.gb, f.callback(f.b, "SUCCESS"), 404)
		f.count(t, "node_receipt_evidence where operation_id=?", 1, op)
		f.api("POST", "modules/apply", moduleConfirmation(f.modulePreview("https", "ENABLE")), 200)
		f.settleModule("ENABLED")
		f.api("POST", nodeExecutePath, stale, 409)
	})
}
