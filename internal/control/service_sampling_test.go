package control

import (
	"github.com/google/uuid"
	"net/http/httptest"
	"testing"
)

func checkServiceOutage(t *testing.T, q *request, host, project, service string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	put := func(sql string, args ...any) {
		t.Helper()
		if _, e := q.exec(sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	loc1, loc2 := uuid.NewString(), uuid.NewString()
	for i, id := range []string{loc1, loc2} {
		sel := selector{Kind: "SYSTEMD_UNIT", Unit: []string{"first.service", "second.service"}[i]}
		put("insert into service_log_sources(id,monitor_id,project_id,service_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until) values(?,?,?,?,?,'SYSTEMD',?,1,1,1,0,0,0)", id, service, project, service, host, encode(sel))
	}
	at := now()
	first, second := uuid.NewString(), uuid.NewString()
	for _, window := range []string{first, second} {
		put("insert into maintenance_windows(id,scope_type,scope_id,scope_name,reason,starts_at,ends_at,created_at) values(?,'SERVER',?,'test','overlap',?,?,?)", window, host, at-1000, at+30000, at)
		put("insert into maintenance_window_servers(window_id,server_id,server_name) values(?,?,'test')", window, host)
	}
	sample := func(id, status string) {
		t.Helper()
		c, e := q.claimService(id, true)
		if e != nil || c == nil {
			t.Fatal("claim", e)
		}
		if e = q.finishService(*c, serviceState(status), now()); e != nil {
			t.Fatal(e)
		}
	}
	count := func(sql string, want int, args ...any) {
		t.Helper()
		var got int
		if e := q.row(sql, args...).Scan(&got); e != nil || got != want {
			t.Fatalf("%s = %d, want %d: %v", sql, got, want, e)
		}
	}
	notices := "select count(distinct n.event_id) from service_monitor_notices n join service_monitor_events e on e.id=n.event_id where e.location_id in (?,?)"
	failures := "select count(*) from service_monitor_events where location_id in (?,?) and kind='UNREACHABLE'"
	sample(loc1, "UNREACHABLE")
	sample(loc2, "UNREACHABLE")
	count(failures, 2, loc1, loc2)
	count(notices, 0, loc1, loc2)
	put("update maintenance_windows set ended_at=? where id=?", at, first)
	sample(loc1, "UNREACHABLE")
	count(notices, 0, loc1, loc2)
	put("update maintenance_windows set ended_at=? where id=?", at, second)
	sample(loc1, "UNREACHABLE")
	sample(loc2, "UNREACHABLE")
	count(notices, 1, loc1, loc2)
	count("select count(distinct host_event_id) from service_monitor_events where location_id in (?,?) and kind='UNREACHABLE'", 1, loc1, loc2)
	sample(loc1, "RUNNING")
	count(notices, 1, loc1, loc2)
	sample(loc2, "RUNNING")
	count(notices, 2, loc1, loc2)
	count(failures+" and message like '%维护窗口%'", 2, loc1, loc2)
	count("select count(*) from service_monitor_host_outages where server_id=?", 0, host)
	c, e := q.claimService(loc1, true)
	if e != nil || c == nil {
		t.Fatal(e)
	}
	put("update service_log_sources set selector_json='{\"kind\":\"INVALID\"}' where id=?", loc1)
	if e = q.finishService(*c, serviceState("UNREACHABLE"), now()); e != nil {
		t.Fatal(e)
	}
	count(failures, 2, loc1, loc2)
	path := "service-monitors/" + service + "/refresh?locationId="
	call("POST", path+uuid.NewString(), nil, 404)
	if rows := items(data(call("POST", path+loc1, nil, 201))["items"]); len(rows) != 1 || rows[0] != loc1 {
		t.Fatal(rows)
	}
	put("delete from maintenance_windows where id in (?,?)", first, second)
	put("delete from service_log_sources where id in (?,?)", loc1, loc2)
}

func TestServiceRestartEvidence(t *testing.T) {
	a := runtimeSummary([]observedInstance{{Name: "web", ID: "old", State: "RUNNING"}})
	b := runtimeSummary([]observedInstance{{Name: "web", ID: "new", State: "RUNNING"}})
	changes := serviceChanges(a, b)
	if len(changes) != 1 || changes[0].kind != "RESTARTED" || changes[0].instances[0].ID != "new" {
		t.Fatal(changes)
	}
}
