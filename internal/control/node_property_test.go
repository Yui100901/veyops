package control

import (
	"testing"
)

func (f *actionFixture) addProperties() string {
	c := climateDef()
	c["id"] = "plug.state"
	c["policy"] = object{"reportMode": "DELTA"}
	c["fields"] = append(c["fields"].([]object), object{"key": "powered", "label": "通电", "type": "boolean", "property": "SETTING", "setBy": object{"key": "power.set", "version": 1, "parameter": "on", "withinSeconds": 120}})
	f.create("node-capabilities", c)
	path := "nodes/" + f.a
	f.patch(path, object{"expectedRevision": f.get(path)["revision"], "bindings": []object{nodeRef("plug.state")}})
	return f.identity(f.a, "plug.state", "REPORT", "ISSUE")
}

func plugSample(id string, observed int64, data object) object {
	return object{"messageId": id, "capability": object{"key": "plug.state", "version": 1}, "observedAt": observed, "data": data}
}
func TestPropertyContract(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		c := climateDef()
		c["id"] = "bad.state"
		for _, mut := range []object{{"intervalSeconds": -1}, {"property": "SETTING"}, {"property": "STATE", "setBy": object{"key": "power.set", "version": 1, "parameter": "on", "withinSeconds": 120}}, {"property": "SETTING", "setBy": object{"key": "power.set", "version": 1, "parameter": "on", "withinSeconds": 120}}} {
			orig := climateDef()["fields"].([]object)[0]
			for k, v := range mut {
				orig[k] = v
			}
			c["fields"] = []object{orig}
			f.api("POST", "node-capabilities", c, 400)
		}
		c = climateDef()
		c["id"] = "plug.state"
		delete(c["fields"].([]object)[1], "required")
		f.create("node-capabilities", c)
		path := "nodes/" + f.a
		f.patch(path, object{"expectedRevision": f.get(path)["revision"], "bindings": []object{nodeRef("plug.state")}})
		key := f.identity(f.a, "plug.state", "REPORT", "ISSUE")
		path += "/reports"
		f.devicePost(path, key, plugSample("old", now()-2000, object{"temperature": 20, "humidity": 2}), 200)
		f.devicePost(path, key, plugSample("new", now()-1000, object{"temperature": 21}), 200)
		s := obj(items(f.get(path)["series"])[0])
		if s["reportMode"] != "SNAPSHOT" || at(s, "data", "humidity") != nil || at(s, "properties", "humidity", "quality") != "MISSING" {
			t.Fatal(s)
		}
		for fieldName, bad := range (object{"clear": []string{"humidity"}, "quality": object{"humidity": "GOOD"}, "operationId": "fake", "historical": "yes"}) {
			r := plugSample("bad", now(), object{"temperature": 20})
			r[fieldName] = bad
			want := 400
			if fieldName == "operationId" {
				want = 403
			}
			f.devicePost(path, key, r, want)
		}
	})
}

func TestPropertyDelta(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		key := f.addProperties()
		path := "nodes/" + f.a + "/reports"
		atTime := now() - 10000
		read := func() object { return obj(items(f.get(path)["series"])[0]) }
		preview := f.previewAction(powerAction(object{"nodeId": f.a}))
		sample := plugSample("first", atTime, object{"temperature": 24, "humidity": 41, "powered": false})
		f.devicePost(path, key, sample, 200)
		f.devicePost(path, key, plugSample("late", atTime-20, object{"temperature": 21, "humidity": 42}), 200)
		f.devicePost(path, key, plugSample("later", atTime+20, object{"temperature": 0}), 200)
		got := read()
		if at(got, "data", "humidity") != float64(41) || at(got, "data", "temperature") != float64(0) || at(got, "data", "powered") != false || at(got, "properties", "humidity", "observedAt") != float64(atTime) || at(got, "properties", "temperature", "observedAt") != float64(atTime+20) {
			t.Fatal(got)
		}
		// An older packet may still advance a different field independently.
		f.devicePost(path, key, plugSample("middle", atTime+10, object{"humidity": 40}), 200)
		f.devicePost(path, key, plugSample("z", atTime+10, object{"humidity": 42}), 200)
		f.devicePost(path, key, plugSample("a", atTime+10, object{"humidity": 11}), 200)
		if got = read(); at(got, "data", "humidity") != float64(42) || at(got, "properties", "humidity", "messageId") != "z" {
			t.Fatal(got)
		}
		clear := plugSample("clear", atTime+30, object{})
		clear["clear"] = []string{"humidity"}
		ack := f.devicePost(path, key, clear, 200)
		if encode(ack) != encode(f.devicePost(path, key, clear, 200)) {
			t.Fatal("different retry ack")
		}
		clear["clear"] = []string{"temperature"}
		f.devicePost(path, key, clear, 409)
		if got = read(); at(got, "data", "humidity") != nil || at(got, "properties", "humidity", "quality") != "CLEARED" {
			t.Fatal(got)
		}
		bad := plugSample("bad", atTime+40, object{"temperature": 12})
		bad["quality"] = object{"temperature": "BAD"}
		f.devicePost(path, key, bad, 200)
		if got = read(); at(got, "properties", "temperature", "quality") != "BAD" {
			t.Fatal(got)
		}
		replay := plugSample("replay", atTime+50, object{"temperature": 35})
		replay["historical"] = true
		f.devicePost(path, key, replay, 200)
		if got = read(); at(got, "properties", "temperature", "historical") != true {
			t.Fatal(got)
		}
		f.count(t, "node_reports where live_json='[]' and message_id in ('late','a','z','bad','replay','clear')", 6)
		f.create(nodeExecutePath, confirmAction(preview))
		f.count(t, "node_property_checks", 1)
	})
}

func TestPropertyVerification(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		key := f.addProperties()
		path := "nodes/" + f.a + "/reports"
		f.devicePost(path, key, plugSample("initial", now()-5000, object{"powered": false}), 200)
		calls := f.peer(func(object) string { return "ACCEPTED" })
		defer f.worker()()
		check := func(want string) {
			t.Helper()
			r := f.get(path)
			first := obj(items(r["settings"])[0])
			if first["state"] != want || first["expected"] != true {
				t.Fatal(first, want)
			}
		}
		submit := func() string {
			task := f.submitAction(powerAction(object{"nodeId": f.a}))
			op := f.op(task, f.a)
			f.waitOperation(op, "ACCEPTED")
			check("ACCEPTED")
			f.devicePost("node-actions/"+op+"/receipt", f.ga, f.callback(f.a, "SUCCESS"), 200)
			f.waitDeviceStatus(task, "SUCCESS")
			check("AWAITING_SAMPLE")
			return op
		}
		op := submit()
		if at(items(f.get(path)["series"])[0], "data", "powered") != false {
			t.Fatal("receipt became a measurement")
		}
		report := func(id, operation string, ts int64, v, hist bool) {
			t.Helper()
			sample := plugSample(id, ts, object{"powered": v})
			if operation != "" {
				sample["operationId"] = operation
			}
			if hist {
				sample["historical"] = true
			}
			f.devicePost(path, key, sample, 200)
		}
		report("old", op, now()-4000, true, false)
		report("untagged", "", now()-10, true, false)
		report("backfill", op, now()-5, true, true)
		check("AWAITING_SAMPLE")
		report("measured", op, now(), true, false)
		check("VERIFIED")
		second := submit()
		report("prior-result", op, now()-1, true, false)
		check("AWAITING_SAMPLE")
		report("opposite", second, now(), false, false)
		check("MISMATCH")
		third := submit()
		f.put(t, "update node_action_targets set sent_at=sent_at-121000 where operation_id=?", third)
		report("expired", third, now(), true, false)
		check("TIMEOUT")
		if calls.Load() != 3 {
			t.Fatal("unexpected redispatch", calls.Load())
		}
	})
}
