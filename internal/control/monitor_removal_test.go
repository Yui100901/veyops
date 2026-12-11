package control

import (
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func checkMonitorRemoval(t *testing.T, q *request, service, source, survivor, otherSource, host string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(sql string, want any, args ...any) {
		t.Helper()
		var got any
		if err := q.row(sql, args...).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: got %v want %v (%v)", sql, got, want, err)
		}
	}
	root, member, recovery, incident := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	addEvent := func(id, loc, kind string, at int) {
		put("insert into service_monitor_events(id,location_id,kind,status,level,message,created_at,host_event_id) values(?,?,?,'UNKNOWN','FAILURE','offline',?,?)", id, loc, kind, at, root)
	}
	addEvent(root, source, "UNREACHABLE", 10)
	addEvent(member, otherSource, "UNREACHABLE", 11)
	addEvent(recovery, source, "RECOVERED", 12)
	put("insert into service_monitor_host_outages(server_id,event_id) values(?,?)", host, root)
	put("insert into incident_cases(id,anchor_id,revision,latest_note) values(?,?,1,'retained')", incident, root)
	var owner string
	if err := q.row("select id from users where role='ADMIN' order by id limit 1").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	notice, operation := uuid.NewString(), uuid.NewString()
	put("insert into service_monitor_notices(id,event_id,user_id) values(?,?,?)", notice, root, owner)
	put("insert into operations_notices(id,user_id,event_key,title,message,href,level,created_at) values(?,?,?,'incident','note','old','FAILURE',10)", operation, owner, incident+"/assigned")
	endpoint := "service-monitors/" + service
	if m := data(call("DELETE", endpoint, nil, 200)); m["id"] != service {
		t.Fatal(m)
	}
	call("DELETE", endpoint, nil, 404)
	if m := data(call("GET", endpoint, nil, 200)); m["revision"] != float64(0) || len(items(m["locations"])) != 0 {
		t.Fatal(m)
	}
	check("select suppressed from service_runtime_discovery where service_id=? and server_id=?", int64(1), service, host)
	check("select log_settings_json from services where id=?", encode(collection{Mode: "DOCKER", Servers: []string{}, Locations: []location{}}), service)
	check("select anchor_id from incident_cases where id=?", member, incident)
	check("select event_id from service_monitor_host_outages where server_id=?", member, host)
	check("select href from operations_notices where id=?", "#/service-management/"+survivor+"?locationId="+otherSource+"&eventId="+member, operation)
	check("select delivered_at from service_monitor_notices where event_id=? and id=?", int64(10), member, notice)
	check("select kind from service_monitor_events where id=? and location_id=? and host_event_id=?", "HOST_RECOVERED", recovery, otherSource, member)
	check("select count(*) from audit_logs where action='service_monitor.delete' and resource_id=?", int64(1), service)
	put("delete from operations_notices where id=?", operation)
}
