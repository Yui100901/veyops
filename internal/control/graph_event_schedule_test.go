package control

import "testing"

func TestEventFlowDeferredCause(t *testing.T) {
	var w propertyWindow
	c := propertyCondition{Mode: "CHANGE", Duration: 60}
	apply := func(at int64, val float64, op string) (string, string) {
		return w.transition(c, propertySample{Observed: at, Received: at, Quality: "GOOD", Operation: op}, val, true, 30)
	}
	apply(1000, 20, "")
	apply(2000, 21, "command-one")
	if event, op := apply(62000, 21, ""); event != "property.changed" || op != "command-one" {
		t.Fatal(event, op)
	}
	apply(63000, 22, "command-two")
	apply(64000, 23, "")
	if event, op := apply(124000, 23, ""); event != "property.changed" || op != "" {
		t.Fatal(event, op)
	}
	apply(125000, 24, "command-three")
	if event, op := apply(190000, 24, ""); event != "" || op != "" || w.PendingOperation != "" {
		t.Fatal(event, op, w)
	}
}

func TestEventFlowQueue(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		def := graphCanvas([]any{eventStart("start"), graphStep("wait", "DELAY", object{"delaySeconds": 300}), graphStep("end", "END")}, []any{edge("start", "wait"), edge("wait", "end")}, []any{graphEnd("start", "end")})
		g.publish(def)
		key := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		grant := f.observationGrant(f.s, "climate.report", "SUBSCRIBE", "temperature")
		id := g.eventRule("", flowEventSpec{Name: "按钮队列", Origin: "DEVICE", Entry: "start", Version: 2, Grant: grant, Topic: "device.button", TypeVersion: 1, Age: 120})
		start := func(msg string) string {
			t.Helper()
			v := f.devicePost("nodes/"+f.s+"/events", key, buttonMessage(msg, now()), 200)
			g.sweepEvents(now())
			var run string
			if e := f.q.row("select run_id from flow_event_starts where event_id=? and consumer_id=?", v["id"], id).Scan(&run); e != nil {
				t.Fatal(e)
			}
			return run
		}
		a := start("one")
		if run := g.advance(a); run["status"] != "WAITING" {
			t.Fatal(run["status"])
		}
		b := start("two")
		if run := g.advance(b); run["status"] != "QUEUED" {
			t.Fatal(run["status"])
		}
		g.request("POST", "/runs/"+a+"/cancel", object{}, 201)
		if run := g.advance(a); run["status"] != "CANCELLED" {
			t.Fatal(run["status"])
		}
		if run := g.advance(b); run["status"] != "WAITING" {
			t.Fatal(run["status"])
		}
		g.request("POST", "/runs/"+b+"/cancel", object{}, 201)
		f.count(t, "execution_flow_runs where status='CANCELLED'", 2)
	})
}
