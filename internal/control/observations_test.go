package control

import (
	"fmt"
	"github.com/google/uuid"
	"net/http/httptest"
	"testing"
)

func checkObservations(t *testing.T, q *request, host, project, service string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	put := func(sql string, args ...any) {
		t.Helper()
		if _, e := q.exec(sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	at := now()
	snap := uuid.NewString()
	report := uuid.NewString()
	put("insert into incident_snapshots(id,server_id,server_name,started_at,status) values(?,?,?,?,'RUNNING')", snap, host, "fixture", at-120000)
	if d := data(call("GET", "monitoring/servers/"+host+"/snapshots/"+snap, nil, 200)); d["status"] != "INTERRUPTED" {
		t.Fatal(d)
	}
	call("GET", "monitoring/servers/"+uuid.NewString()+"/snapshots/"+snap, nil, 404)
	put("insert into configuration_inspections(id,created_at,summary_json,report_json) values(?,0,?,?)", report, encode(object{"id": report}), encode(object{"id": report}))
	if data(call("GET", "configuration-inspections?page=1", nil, 200))["total"] != float64(1) {
		t.Fatal("inspection missing")
	}
	call("GET", "configuration-inspections/baselines", nil, 200)
	call("GET", "configuration-inspections/"+report, nil, 200)
	source := uuid.NewString()
	put("insert into service_monitors(id,name,revision,project_id,service_id) values(?,'test',1,?,?) on conflict(id) do nothing", service, project, service)
	put("insert into service_log_sources(id,monitor_id,project_id,service_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until) values(?,?,?,?,?,'SYSTEMD','{}',1,1,1,0,0,0)", source, service, project, service, host)
	for i := range 3 {
		put("insert into service_log_entries(id,source_id,instance_id,instance_name,at,stream,message) values(?,?,'nginx.service','Nginx',?,'journal','100%_ok')", fmt.Sprintf("%064x", i), source, at)
	}
	logs := "projects/" + project + "/services/" + service + "/logs/entries?limit=1&q=%25_"
	page := data(call("GET", logs, nil, 200))
	cursor := field(page, "nextCursor")
	if cursor == "" {
		t.Fatal("log cursor missing", page)
	}
	page2 := data(call("GET", logs+"&before="+cursor, nil, 200))
	if cursor == page2["nextCursor"] {
		t.Fatal("log cursor stuck")
	}
	call("GET", "projects/"+uuid.NewString()+"/services/"+service+"/logs/entries", nil, 404)
	scope := object{"scopeType": "SERVER", "scopeId": host}
	preview := data(call("POST", "maintenance-windows/preview", scope, 201))
	scope["startsAt"] = at - 100
	scope["endsAt"] = at + 86400000
	scope["reason"] = "fixture"
	scope["revision"] = "stale"
	call("POST", "maintenance-windows", scope, 409)
	scope["revision"] = preview["revision"]
	w := data(call("POST", "maintenance-windows", scope, 201))
	if w["state"] != "ACTIVE" {
		t.Fatal(w)
	}
	call("GET", "maintenance-windows", nil, 200)
	end := "maintenance-windows/" + field(w, "id") + "/end"
	if data(call("POST", end, nil, 201))["state"] != "ENDED" {
		t.Fatal("end failed")
	}
	call("POST", end, nil, 201)
	count := func() float64 {
		return data(call("GET", "notifications/unread-count", nil, 200))["unreadCount"].(float64)
	}
	n := count()
	if n < 2 {
		t.Fatal("receipt notices missing", n)
	}
	var notice string
	if e := q.row("select id from operations_notices where read_at is null order by id limit 1").Scan(&notice); e != nil {
		t.Fatal(e)
	}
	read := "notifications/" + notice + "/read"
	call("PATCH", read, nil, 200)
	call("PATCH", read, nil, 200)
	if count() != n-1 {
		t.Fatal("read was not idempotent")
	}
	call("PATCH", "notifications/"+uuid.NewString()+"/read", nil, 404)
	call("PATCH", "notifications/read-all", nil, 200)
	if count() != 0 {
		t.Fatal("unread notices remain")
	}
}
