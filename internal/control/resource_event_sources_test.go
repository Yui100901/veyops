package control

import (
	"github.com/google/uuid"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestResourceEventConnections(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		srv := httptest.NewTLSServer(f.q.api.DeviceListener())
		defer srv.Close()
		defer f.q.api.StopDeviceSockets()
		s := f.socket(f.s, "probe", "climate.report", "REPORT")
		open := func() peerSocket {
			c := dialSocket(t, srv, s.path, s.secret, 101)
			c.send(s.hello)
			c.read("WELCOME")
			c.send(object{"type": "HEARTBEAT"})
			c.read("PONG")
			return c
		}
		c := open()
		stamp := now()
		press := buttonMessage("press", stamp-1)
		press["type"] = "EVENT"
		c.send(press)
		ack := c.read("ACK")
		c.send(press)
		if c.read("ACK")["id"] != ack["id"] {
			t.Fatal("event replay")
		}
		sweep := func(delta int64) {
			t.Helper()
			if e := f.q.api.EventSweep(eventOwner)(t.Context(), stamp+delta); e != nil {
				t.Fatal(e)
			}
		}
		sweep(1)
		sweep(6000)
		f.count(t, "resource_events where event_type='node.online'", 1)
		f.count(t, "resource_events where event_type='device.button'", 1)
		f.count(t, "node_reports", 0)
		drop := func(c peerSocket) {
			_ = c.CloseNow()
			deadline := time.Now().Add(2 * time.Second)
			for f.q.api.sockets.State(s.endpoint).State == "ONLINE" {
				if time.Now().After(deadline) {
					t.Fatal("stale socket")
				}
				time.Sleep(time.Millisecond * 10)
			}
		}
		drop(c)
		sweep(12000)
		c = open()
		sweep(13000)
		sweep(19000)
		f.count(t, "resource_events where event_type='node.offline'", 0)
		drop(c)
		sweep(25000)
		sweep(31000)
		sweep(38000)
		f.count(t, "resource_events where event_type='node.offline'", 1)
		f.count(t, "node_presence where state='OFFLINE'", 1)
	})
}
func TestResourceEventBridges(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		at := now() - 1000
		monitor, source := uuid.NewString(), uuid.NewString()
		f.put(t, "insert into service_monitors(id,name,revision,runtime_name) values(?,'test',1,'runtime')", monitor)
		f.put(t, "insert into service_log_sources(id,monitor_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until) values(?,?,?,'SYSTEMD','{}',1,1,0,0,0,0)", source, monitor, f.server)
		for _, pair := range [][2]string{{"RUNNING", "STOPPED"}, {"STOPPED", "RUNNING"}} {
			_, e := f.q.jobTransaction(func() (any, error) {
				return nil, f.q.serviceEvents(serviceClaim{id: source, server: f.server, previous: runtimeReading{status: pair[0]}}, runtimeReading{status: pair[1], message: "test"}, at, false)
			})
			if e != nil {
				t.Fatal(e)
			}
		}
		got := f.get("service-monitors/" + monitor + "/timeline")
		if len(items(got["items"])) != 2 || !strings.Contains(encode(got), "service.recovered") || !strings.Contains(encode(got), source) {
			t.Fatal(got)
		}
		for i, status := range []string{"FAILED", "SUCCESS"} {
			id := uuid.NewString()
			f.put(t, `insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,finished_at,execution_server_id)
                values(?,?,?,1,'start','demo','u',?,'h','h','{}',?,0,?,?)`, id, f.project, f.project, id, status, at+int64(i), f.server)
			for j, kind := range []string{"BUILD", "DEPLOY_ARTIFACT"} {
				f.put(t, `insert into execution_node_runs(id,run_id,node_id,name,node_type,position,status,log,finished_at) values(?,?,?,'Compile',?,?,?,'PRIVATE',?)`, uuid.NewString(), id, kind, kind, j, status, at+int64(i))
			}
		}
		for range 2 {
			if e := f.q.api.EventSweep(eventOwner)(t.Context(), now()); e != nil {
				t.Fatal(e)
			}
		}
		got = f.get("projects/" + f.project + "/events")
		if len(items(got["items"])) != 6 || strings.Contains(encode(got), "PRIVATE") {
			t.Fatal(got)
		}
		for _, typ := range []string{"build.failed", "build.succeeded", "release.failed", "release.succeeded", "flow.failed", "flow.succeeded"} {
			if !strings.Contains(encode(got), typ) {
				t.Fatal(typ)
			}
		}
		f.count(t, "operations_notices", 0)
	})
}
