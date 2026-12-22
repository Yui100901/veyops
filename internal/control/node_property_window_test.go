package control

import (
	"fmt"
	"sync"
	"testing"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
)

func heatCondition() object {
	return object{"field": "temperature", "mode": "HIGH", "threshold": 30, "recovery": 28, "durationSeconds": 180, "reminderSeconds": 1800, "reentrySeconds": 120}
}

func TestPropertyWindow(t *testing.T) {
	var c propertyCondition
	if nodeDecode(heatCondition(), &c) != nil {
		t.Fatal("condition")
	}
	w := propertyWindow{}
	sample := func(seconds int, n float64, event, why string) {
		t.Helper()
		stamp := int64(1000000 + seconds*1000)
		got := w.observe(c, propertySample{Observed: stamp, Received: stamp, Quality: "GOOD"}, n, true, 30)
		if got != event || why != "" && w.Reason != why {
			t.Fatalf("t=%d %.1f got %s %+v", seconds, n, got, w)
		}
	}
	sample(0, 30, "", "IN_RANGE")
	sample(1, 31, "", "DURATION")
	sample(61, 35, "", "DURATION")
	sample(120, 29, "", "INTERRUPTED")
	sample(121, 35, "", "DURATION")
	sample(182, 34, "", "GAP_RESTART")
	for s := 242; s <= 302; s += 60 {
		sample(s, 34, "", "DURATION")
	}
	sample(361, 34, "", "DURATION")
	sample(362, 34, "property.triggered", "SUSTAINED")
	for s := 422; s < 2162; s += 60 {
		sample(s, 34, "", "REMINDER_WAIT")
	}
	sample(2161, 34, "", "REMINDER_WAIT")
	sample(2162, 34, "property.reminder", "REMINDER_DUE")
	sample(2163, 28, "", "HYSTERESIS")
	if !w.expire(w.Expires) || !w.Active || w.Reason != "GAP" || w.Next != 0 {
		t.Fatal(w)
	}
	sample(2600, 32, "", "GAP_RESTART")
	sample(2610, 27.99, "property.recovered", "RECOVERED")
	c.Duration = 0
	sample(2611, 31, "", "REENTRY")
	sample(2700, 31, "", "REENTRY")
	sample(2730, 31, "property.triggered", "SUSTAINED")
	if w.Cycle != 2 {
		t.Fatal(w)
	}
	c.Mode, c.Threshold, c.Recovery = "LOW", c.Recovery, c.Threshold
	w = propertyWindow{}
	sample(2800, 28, "", "IN_RANGE")
	sample(2801, 27, "property.triggered", "SUSTAINED")
	sample(2802, 30, "", "HYSTERESIS")
	sample(2803, 30.5, "property.recovered", "RECOVERED")

	c = propertyCondition{Mode: "CHANGE", Duration: 5, Reentry: 30}
	w = propertyWindow{}
	sample(0, 20, "", "BASELINE")
	sample(1, 22, "", "DURATION")
	sample(5, 23, "", "DURATION")
	sample(6, 20, "", "UNCHANGED")
	sample(7, 21, "", "DURATION")
	sample(12, 21, "property.changed", "CHANGED")
	sample(13, 22, "", "DURATION")
	sample(20, 22, "", "REENTRY")
	sample(42, 22, "property.changed", "CHANGED")
	sample(120, 23, "", "BASELINE")
}

func propertyReport(q *request, id string, stamp, received int64, value float64, src device.Source, quality string) error {
	msg := fmt.Sprintf("sample-%d", stamp)
	data := object{"temperature": value, "humidity": float64(55)}
	o := object{"observedAt": float64(stamp)}
	if quality != "" {
		o["quality"] = object{"temperature": quality}
	}
	if src.Protocol == "" {
		src.Protocol = "HTTPS"
	}
	_, err := q.persistReportAt(id, nodeCapabilityRef{"climate.report", 1}, msg, data, o, src, received)
	return err
}

func (f *nodeFixture) thermalGroup() (string, string, string) {
	f.seedDefinitions()
	a, b := f.device("sensor", "温度计 A"), f.device("sensor", "温度计 B")
	f.identity(a, "climate.report", "REPORT", "ISSUE")
	f.identity(b, "climate.report", "REPORT", "ISSUE")
	group := f.group("冷库", a, b)
	path := f.issueProjectGrant(f.project, grantTerms{Subject: "u", Purpose: "SUBSCRIBE", Ref: newResourceRef("NODE_GROUP", field(group, "id")), Capability: nodeCapabilityRef{"climate.report", 1}, Fields: []string{"temperature"}})
	return path + "/property-rules", a, b
}

func TestPropertyRuleContinuity(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		path, a, b := f.thermalGroup()
		for key, v := range (object{"mode": "HOT", "threshold": 25, "reminderSeconds": -1, "durationSeconds": 1.1, "field": "humidity", "command": "x"}) {
			c := heatCondition()
			c[key] = v
			f.api("POST", path, object{"condition": c, "enabled": true}, 400)
		}
		body := object{"condition": heatCondition(), "enabled": true}
		rule := f.create(path, body)
		id := field(rule, "id")
		get := func(node string) object {
			t.Helper()
			list := f.get(path)
			if len(items(list["fields"])) != 1 {
				t.Fatal(list)
			}
			states := items(obj(items(list["items"])[0])["states"])
			return obj(findObject(states, "nodeId", node)["window"])
		}
		if get(a)["reason"] != "CREATED" {
			t.Fatal(get(a))
		}
		base := now() + 1000
		submit := func(node string, sec int, delay int64, v float64, src device.Source, quality string) error {
			q := f.q.api.recoveryRequest(t.Context())
			_, e := q.jobTransaction(func() (any, error) {
				stamp := base + int64(sec)*1000
				return nil, propertyReport(q, node, stamp, stamp+delay, v, src, quality)
			})
			return e
		}
		send := func(node string, seconds int, n float64) {
			t.Helper()
			if err := submit(node, seconds, 0, n, device.Source{}, ""); err != nil {
				t.Fatal(err)
			}
		}
		send(a, 0, 32)
		send(a, 60, 32)
		send(b, 60, 32)
		send(a, 120, 32)
		if get(a)["since"] == get(b)["since"] {
			t.Fatal("shared clock")
		}
		if err := f.q.api.Database.Close(); err != nil {
			t.Fatal(err)
		}
		db, err := store.Open(t.Context(), driver, location, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		if err = db.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.q.api = New(db, false)
		r := chi.NewRouter()
		modules, _ := Modules("*")
		f.q.api.Register(r, modules, "restarted")
		f.router = r
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if err := submit(a, 180, 0, 32, device.Source{}, ""); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		f.count(t, "resource_events where origin='PROPERTY' and event_type='property.triggered' and source_id=?", 1, a)
		if get(a)["active"] != true || get(b)["active"] != false {
			t.Fatal(get(a), get(b))
		}
		send(a, 179, 26)
		send(a, 180, 32)
		for i, tc := range []struct {
			src          device.Source
			delay        int64
			quality, why string
		}{
			{device.Source{Historical: true}, 0, "", "HISTORICAL"},
			{device.Source{Protocol: "MQTT", Retained: true}, 0, "", "RETAINED"},
			{device.Source{}, 0, "BAD", "BAD"},
			{device.Source{}, 120001, "", "STALE"},
			{device.Source{}, -100, "", "CLOCK_SKEW"},
		} {
			if e := submit(a, 181+i*180, tc.delay, 25, tc.src, tc.quality); e != nil {
				t.Fatal(e)
			}
			if w := get(a); w["reason"] != tc.why || w["active"] != true {
				t.Fatal(w)
			}
		}
		f.count(t, "resource_events where origin='PROPERTY'", 1)
		send(a, 1000, 28)
		send(a, 1010, 27)
		send(b, 1000, 34)
		if get(b)["reason"] != "GAP_RESTART" {
			t.Fatal(get(b))
		}
		send(b, 1180, 34)
		f.count(t, "resource_events where origin='PROPERTY'", 3)
		f.count(t, "resource_events where origin='PROPERTY' and source_id=? and event_type='property.recovered'", 1, a)
		body["expectedRevision"] = 1
		f.api("PUT", path+"/"+id, body, 200)
		f.api("PUT", path+"/"+id, body, 409)
		if w := get(b); w["reason"] != "REVISION" || w["cycle"] != float64(0) || w["active"] != false || w["since"] != nil {
			t.Fatal(w)
		}
		send(b, 1200, 35)
		if get(b)["reason"] != "DURATION" {
			t.Fatal(get(b))
		}
		f.api("DELETE", path+"/"+id, nil, 409)
		body["expectedRevision"], body["enabled"] = 2, false
		f.api("PUT", path+"/"+id, body, 200)
		send(b, 1380, 35)
		if w := get(b); w["status"] != "DISABLED" {
			t.Fatal(w)
		}
		f.count(t, "resource_events where origin='PROPERTY'", 3)
		f.api("DELETE", path+"/"+id, nil, 200)
		f.count(t, "property_rule_states", 0)
	})
}

func TestPropertyRuleSynthetic(t *testing.T) {
	if testing.Short() {
		t.Skip("synthetic reports")
	}
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		path, a, _ := f.thermalGroup()
		f.create(path, object{"condition": heatCondition(), "enabled": true})
		base := now() + 1000
		send := func(start, count, interval int, value float64) {
			t.Helper()
			q := f.q.api.recoveryRequest(t.Context())
			_, err := q.jobTransaction(func() (any, error) {
				for i := range count {
					stamp := base + 1000*int64(start+i*interval)
					if err := propertyReport(q, a, stamp, stamp, value, device.Source{}, ""); err != nil {
						return nil, err
					}
				}
				return nil, nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		for start := 0; start < 10000; start += 100 {
			send(start, 100, 1, 25)
		}
		f.count(t, "node_reports", 10000)
		f.count(t, "resource_events where origin='PROPERTY'", 0)
		f.count(t, "execution_flow_runs", 0)
		f.count(t, "tasks", 0)
		t.Log("10,000 fresh normal reports: IN_RANGE, no property events, flow runs or tasks")
		send(10000, 4, 60, 31)
		send(10200, 1, 1, 27)
		f.count(t, "resource_events where origin='PROPERTY'", 2)
		f.count(t, "resource_events where event_type='property.triggered' and evidence_json like '%SUSTAINED%'", 1)
		f.count(t, "resource_events where event_type='property.recovered' and evidence_json like '%RECOVERED%'", 1)
		f.count(t, "execution_flow_runs", 0)
		f.count(t, "tasks", 0)
		t.Log("4 matching samples over 180s + 1 recovery: SUSTAINED → RECOVERED")
	})
}
