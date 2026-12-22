package control

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func eventStart(id string) object {
	return graphStep(id, "START", object{"start": object{"allowedSources": []string{"RESOURCE_EVENT"}, "scheduling": object{"mode": "FIFO", "timeoutSeconds": 300}}})
}

func eventGraph() object {
	return graphCanvas([]any{
		eventStart("record"), graphStep("observe", "LOG", object{"message": "received"}),
		graphStep("end", "END", object{"reads": []object{refValue("source", "EVENT", "resourceId", "TEXT", "FAIL"), refValue("trace", "EVENT", "traceId", "TEXT", "FAIL"), refValue("value", "EVENT", "number", "NUMBER", "FAIL")}}),
		eventStart("other"), graphStep("fail", "LOG", object{"message": "missing input", "reads": []object{refValue("absent", "EVENT", "upstreamStatus", "TEXT", "FAIL")}}), graphStep("done", "END"),
		graphStep("manual", "START"), graphStep("pass", "LOG", object{"message": "manual"}), graphStep("exit", "END"),
	}, []any{edge("record", "observe"), edge("observe", "end"), edge("other", "fail"), edge("fail", "done"), edge("manual", "pass"), edge("pass", "exit")}, []any{graphEnd("record", "end"), graphEnd("other", "done"), graphEnd("manual", "exit")})
}

func (g *graphFixture) eventRule(id string, s flowEventSpec) string {
	g.t.Helper()
	if id == "" {
		id = "ev-" + uuid.NewString()
	}
	body := object{"id": id, "rule": s}
	plan := g.request("POST", "/event-triggers/preflight", body, 200)
	body["expectedPlan"] = plan["plan"]
	saved := g.request("POST", "/event-triggers", body, 201)
	if saved["revision"] != float64(1) || saved["enabled"] != true || saved["id"] != id {
		g.t.Fatal(saved)
	}
	return id
}
func (g *graphFixture) lastEvent(id string) object {
	g.t.Helper()
	rows := items(g.request("GET", "/event-triggers/"+id+"/history", nil, 200)["items"])
	if len(rows) == 0 {
		g.t.Fatal("no delivery", id)
	}
	return obj(rows[0])
}
func (g *graphFixture) sweepEvents(at int64) {
	g.t.Helper()
	if err := g.q.api.EventSweep(eventOwner)(g.t.Context(), at); err != nil {
		g.t.Fatal(err)
	}
}

func TestEventFlowFanout(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		g.publish(eventGraph())
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		grant := f.observationGrant(f.s, "climate.report", "SUBSCRIBE", "temperature")
		condition := heatCondition()
		condition["durationSeconds"], condition["reentrySeconds"] = 0, 0
		property := f.create(grantsURL(f.project)+"/"+grant+"/property-rules", object{"enabled": true, "condition": condition})
		cfg := flowEventSpec{Name: "温度告警", Entry: "record", Version: 2, Grant: grant, Origin: "PROPERTY", Property: field(property, "id"), Topic: "property.triggered", TypeVersion: 1, Field: "temperature", Age: 120}
		first := g.eventRule("", cfg)
		cfg.Entry = "other"
		second := g.eventRule("", cfg)
		if n := len(items(g.request("GET", "/event-triggers", nil, 200)["items"])); n != 2 {
			t.Fatal(n)
		}
		path := "nodes/" + f.s + "/reports"
		msg := climateMessage("high", now(), 33, 30)
		f.devicePost(path, token, msg, 200)
		f.devicePost(path, token, msg, 200)
		f.count(t, "resource_event_deliveries where status='PENDING'", 2)
		atMillis := now()
		// A crash between insertion and recording the outcome must leave no run.
		crash := func(q *request, v resourceEvent, w object, at int64) (eventResult, error) {
			result, e := applyEvent(q, v, w, at)
			if e != nil || result.status != "DELIVERED" {
				t.Errorf("enqueue %v %v", result, e)
			}
			return eventResult{}, errors.New("interrupted")
		}
		if e := f.q.api.eventSweep(eventOwner, crash)(t.Context(), atMillis); e != nil {
			t.Fatal(e)
		}
		f.count(t, "execution_flow_runs", 0)
		f.count(t, "flow_event_starts", 0)
		f.count(t, "resource_event_deliveries where status='RETRY'", 2)
		restarted := New(f.q.api.Database, false)
		var wait sync.WaitGroup
		for range 4 {
			wait.Go(func() {
				if err := restarted.EventSweep(eventOwner)(t.Context(), atMillis+3000); err != nil {
					t.Error(err)
				}
			})
		}
		wait.Wait()
		f.count(t, "execution_flow_runs where execution_server_id is null and trigger_type='RESOURCE_EVENT'", 2)
		a, b := g.lastEvent(first), g.lastEvent(second)
		if a["status"] != "DELIVERED" || b["status"] != "DELIVERED" || a["runId"] == b["runId"] || a["eventId"] != b["eventId"] {
			t.Fatal(a, b)
		}
		if r := g.advance(field(b, "runId")); r["status"] != "FAILED" {
			t.Fatal(r["nodes"])
		}
		run := g.advance(field(a, "runId"))
		if run["status"] != "SUCCESS" || at(run, "trigger", "number") != float64(33) || at(run, "trigger", "resourceId") != f.s || at(run, "trigger", "traceId") != a["traceId"] || at(run, "trigger", "humidity") != nil || at(run, "schedule", "mode") != "FIFO" {
			t.Fatal(run["status"], run["trigger"], run["schedule"], run["nodes"])
		}
		f.put(t, "update resource_event_deliveries set status='PENDING',due_at=0")
		g.sweepEvents(now())
		f.count(t, "execution_flow_runs", 2)
		if !strings.Contains(field(g.lastEvent(first), "reason"), "重复") {
			t.Fatal(g.lastEvent(first))
		}
		g.request("POST", "/event-triggers/"+second+"/pause", object{"expectedRevision": 1}, 200)
		f.devicePost(path, token, climateMessage("normal", now(), 25, 30), 200)
		f.devicePost(path, token, climateMessage("again", now(), 35, 30), 200)
		g.sweepEvents(now())
		f.count(t, "execution_flow_runs where flow_id='record'", 2)
		f.count(t, "execution_flow_runs where flow_id='other'", 1)
		f.count(t, "tasks", 0)
	})
}

func TestEventFlowSafety(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		g.publish(eventGraph())
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		grant := f.observationGrant(f.s, "climate.report", "SUBSCRIBE", "temperature")
		cfg := flowEventSpec{Name: "按钮", Entry: "record", Version: 2, Grant: grant, Origin: "DEVICE", Topic: "device.button", TypeVersion: 1, Field: "temperature", Age: 60, Cooldown: 30}
		id := "ev-" + uuid.NewString()
		for _, tc := range []struct {
			code int
			edit func(*flowEventSpec)
		}{
			{403, func(s *flowEventSpec) { s.Entry = "manual" }},
			{403, func(s *flowEventSpec) { s.Field = "humidity" }},
			{403, func(s *flowEventSpec) { s.Resource = f.a }},
			{409, func(s *flowEventSpec) { s.Version = 1 }},
			{400, func(s *flowEventSpec) { s.Age = 121 }},
			{400, func(s *flowEventSpec) { s.Topic = "property.triggered" }},
			{400, func(s *flowEventSpec) { s.Field = "" }},
		} {
			s := cfg
			tc.edit(&s)
			g.request("POST", "/event-triggers/preflight", object{"id": id, "rule": s}, tc.code)
		}
		g.request("POST", "/event-triggers", object{"id": id, "rule": cfg, "expectedPlan": "wrong"}, 409)
		g.eventRule(id, cfg)
		g.request("POST", "/event-triggers", object{"id": id, "rule": cfg}, 409)
		path := "nodes/" + f.s + "/events"
		send := func(key string) string {
			msg := buttonMessage(key, now())
			ack := f.devicePost(path, token, msg, 200)
			f.devicePost(path, token, msg, 200)
			return field(ack, "id")
		}
		check := func(event, reason string) {
			t.Helper()
			f.count(t, "resource_event_deliveries where consumer_id=? and event_id=? and status='SUPPRESSED' and reason like ?", 1, id, event, "%"+reason+"%")
		}
		expired := send("expired")
		g.sweepEvents(now() + 61000)
		check(expired, "过期")
		first := send("valid")
		g.sweepEvents(now())
		f.count(t, "resource_event_deliveries where event_id=? and status='DELIVERED' and duplicates=1", 1, first)
		second := send("limited")
		g.sweepEvents(now())
		check(second, "重入")
		third := send("deep")
		f.put(t, "update resource_events set depth=6 where id=?", third)
		g.sweepEvents(now())
		check(third, "深度")
		loop := send("loop")
		f.put(t, "update resource_events set trace_id=? where id=?", first, loop)
		g.sweepEvents(now())
		check(loop, "回环")
		cross := send("cross")
		f.put(t, "update resource_events set project_id='different' where id=?", cross)
		g.sweepEvents(now())
		check(cross, "授权")
		f.put(t, "update flow_event_starts set started_at=1")
		changed := send("changed")
		f.put(t, "update execution_graphs set published_version=1 where project_id=?", f.project)
		g.sweepEvents(now())
		check(changed, "版本")
		f.put(t, "update execution_graphs set published_version=2 where project_id=?", f.project)
		revoked := send("revoked")
		f.api("POST", grantsURL(f.project)+"/"+grant+"/revoke", object{"expectedRevision": 1}, 200)
		g.sweepEvents(now())
		check(revoked, "授权")
		paused := send("pending")
		g.request("POST", "/event-triggers/"+id+"/pause", object{"expectedRevision": 1}, 200)
		g.sweepEvents(now())
		check(paused, "停用")
		f.count(t, "execution_flow_runs", 1)
		f.count(t, "tasks", 0)
	})
}
