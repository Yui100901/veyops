package control

import (
	"testing"

	"github.com/google/uuid"
)

func TestEventFlowOrigins(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		g.publish(pairedGraph(flowEventKind))
		key := f.addProperties()
		climate := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		logs := f.observationGrant(f.a, "plug.state", "SUBSCRIBE", "temperature")
		grant := f.observationGrant(f.s, "climate.report", "SUBSCRIBE", "temperature")
		ids := map[string]string{}
		add := func(source, topic, origin string, version int) {
			s := flowEventSpec{Name: topic, Entry: "auto", Version: 2, Origin: origin, Topic: topic, TypeVersion: version, Age: 120, Grant: source}
			if origin == "DELIVERY" {
				s.SourceEntry = "other"
			}
			ids[topic] = g.eventRule("", s)
		}
		add(grant, "device.button", "DEVICE", 1)
		add(grant, "node.online", "PRESENCE", 1)
		add(grant, "node.offline", "PRESENCE", 1)
		add(logs, "log.failed", "LOG", 2)
		add("", "build.failed", "DELIVERY", 1)
		add("", "flow.succeeded", "FLOW", 1)
		path := "nodes/" + f.a + "/logs"
		spec := logRule{Name: "超时", Capability: nodeCapabilityRef{"plug.state", 1}, Pattern: "failed", Output: "EVENT", EventType: "log.failed", EventVersion: 2, Severity: "ERROR"}
		f.create(path+"/rules", object{"spec": spec})
		f.devicePost(path, key, logFrame("hit", "connection failed"), 200)
		f.devicePost(path, key, logFrame("ok", "connected"), 200)
		if err := f.q.api.ExtractLogs(eventOwner)(t.Context(), now()); err != nil {
			t.Fatal(err)
		}
		button := buttonMessage("skip", now())
		button["typeVersion"] = 2
		f.devicePost("nodes/"+f.s+"/events", climate, button, 200)
		f.devicePost("nodes/"+f.s+"/events", climate, buttonMessage("button", now()), 200)
		run := uuid.NewString()
		f.put(t, `insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,finished_at,execution_server_id)
   values(?,?,?,2,'other','demo','u',?,'h','h','{}','FAILED',0,?,?)`, run, f.project, f.project, run, now(), f.server)
		f.put(t, `insert into execution_node_runs(id,run_id,node_id,name,node_type,position,status,log,finished_at) values(?,?,'compile','Compile','BUILD',0,'FAILED','PRIVATE',?)`, uuid.NewString(), run, now())
		at := now()
		g.sweepEvents(at)
		g.sweepEvents(at + 6000)
		f.put(t, "update node_presence set expires_at=? where node_id=?", at+8000, f.s)
		g.sweepEvents(at + 9000)
		g.sweepEvents(at + 15000)
		f.count(t, "flow_event_starts", 5)
		for _, topic := range []string{"device.button", "node.online", "node.offline", "log.failed", "build.failed"} {
			d := g.lastEvent(ids[topic])
			if d["status"] != "DELIVERED" || d["eventType"] != topic {
				t.Fatal(topic, d)
			}
			f.count(t, "flow_event_starts where consumer_id=?", 1, ids[topic])
		}
		f.count(t, "execution_flow_runs where trigger_type='RESOURCE_EVENT' and (execution_server_id is not null or inputs_json like '%PRIVATE%' or inputs_json like '%connection failed%')", 0)
		// A completed event flow is a new project fact. Its trace is preserved
		// through the result bridge, so a second subscription can run only once.
		first := g.lastEvent(ids["build.failed"])
		if got := g.advance(field(first, "runId")); got["status"] != "SUCCESS" {
			t.Fatal(got["nodes"])
		}
		g.sweepEvents(now())
		next := g.lastEvent(ids["flow.succeeded"])
		if next["status"] != "DELIVERED" || next["traceId"] != first["traceId"] || next["depth"] != float64(1) {
			t.Fatal(next)
		}
		if got := g.advance(field(next, "runId")); got["status"] != "SUCCESS" {
			t.Fatal(got["nodes"])
		}
		g.sweepEvents(now())
		f.count(t, "flow_event_starts", 6)
		f.count(t, "resource_event_deliveries where consumer_id=? and status='SUPPRESSED' and reason like '%回环%'", 1, ids["flow.succeeded"])
	})
}
