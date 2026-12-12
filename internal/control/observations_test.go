package control

import (
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"net/http/httptest"
	"testing"
)

func checkObservations(t *testing.T, q *request, host, project, service string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	checkDiscoveryRoutes(t, q, host, project, service, call)
	checkAddressSampling(t, q, service)
	checkManualAddressReport(t, q, service, call, data)
	put := func(sql string, args ...any) {
		t.Helper()
		if _, e := q.exec(sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	environment, versionReport := uuid.NewString(), uuid.NewString()
	put("insert into environments(id,project_id,name,slug,created_at,updated_at) values(?,?,'check','version-check',0,0)", environment, project)
	put(`insert into service_version_reports(id,service_id,environment_id,created_at,finished_at,counts_json,targets_json) values(?,?,?,12,14,'{"DRIFT":1}','[{"status":"DRIFT"}]')`, versionReport, service, environment)
	testReleaseHistory(t, q, project, service, environment, host, versionReport, call, data)
	testSourceReviewHistory(t, q, project, service, environment, call)
	detail := "/services/" + service + "/version-checks/" + versionReport
	result := data(call("GET", "projects/"+project+detail, nil, 200))
	if result["environmentId"] != environment || obj(result["counts"])["DRIFT"] != float64(1) || obj(items(result["targets"])[0])["status"] != "DRIFT" {
		t.Fatal(result)
	}
	call("GET", "projects/"+uuid.NewString()+detail, nil, 404)
	at := now()
	snap := uuid.NewString()
	report := uuid.NewString()
	put("insert into incident_snapshots(id,server_id,server_name,started_at,status) values(?,?,?,?,'RUNNING')", snap, host, "fixture", at-120000)
	if d := data(call("GET", "monitoring/servers/"+host+"/snapshots/"+snap, nil, 200)); d["status"] != "INTERRUPTED" {
		t.Fatal(d)
	}
	call("GET", "monitoring/servers/"+uuid.NewString()+"/snapshots/"+snap, nil, 404)
	call("GET", "monitoring/settings", nil, 200)
	checkMonitorPolicies(t, q, host, call, data)
	call("GET", "monitoring/servers?summary=true", nil, 200)
	sample := object{"cpuPercent": nil, "network": []object{}, "disks": []object{}, "memory": object{"usedBytes": 1, "totalBytes": 4}}
	put("insert into monitor_samples(id,server_id,at,metrics_json) values(?,?,?,?)", uuid.NewString(), host, at, encode(sample))
	trend := data(call("GET", "monitoring/servers/"+host+"?hours=1&metric=memory", nil, 200))
	if points := items(trend["series"]); len(points) != 1 || obj(points[0])["breakBefore"] != true || obj(points[0])["value"] != float64(25) {
		t.Fatal(trend)
	}
	group := uuid.NewString()
	put("insert into server_groups(id,name,created_at) values(?,'baseline group',0)", group)
	put("insert into server_group_members(group_id,server_id,created_at) values(?,?,0)", group, host)
	facts := object{"id": report, "groupId": group, "groupVersionAtSampling": 0, "hosts": []object{{"serverId": host, "name": "ref", "fields": []object{{"key": "kernel", "actual": "6.8"}}}}}
	put("insert into configuration_inspections(id,group_id,created_at,summary_json,report_json) values(?,?,0,?,?)", report, group, encode(object{"id": report}), encode(facts))
	path := "configuration-inspections/baselines/" + group
	confirm := object{"reportId": report, "referenceServerId": host, "expectedVersion": 0, "confirmed": true, "fields": []string{"kernel"}}
	if v := data(call("POST", path, confirm, 201)); obj(v["values"])["kernel"] != "6.8" {
		t.Fatal(v)
	}
	call("POST", path, confirm, 409)
	cadence := object{"expectedVersion": 1, "expectedIntervalMinutes": nil, "intervalMinutes": 15}
	call("PATCH", path+"/schedule", cadence, 200)
	call("PATCH", path+"/schedule", cadence, 409)
	if data(call("GET", "configuration-inspections?page=1", nil, 200))["total"] != float64(1) {
		t.Fatal("inspection missing")
	}
	call("GET", "configuration-inspections/baselines", nil, 200)
	call("GET", "configuration-inspections/"+report, nil, 200)
	file := call("GET", "configuration-inspections/"+report+"/export", nil, 200)
	if file.Header().Get("Content-Disposition") != `attachment; filename="configuration-`+report+`.json"` || !json.Valid(file.Body.Bytes()) {
		t.Fatal("invalid inspection download")
	}
	call("GET", "configuration-inspections/"+uuid.NewString()+"/export", nil, 404)
	source := uuid.NewString()
	put("insert into service_monitors(id,name,revision,project_id,service_id) values(?,'test',1,?,?) on conflict(id) do nothing", service, project, service)
	put("insert into service_log_sources(id,monitor_id,project_id,service_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until) values(?,?,?,?,?,'SYSTEMD','{}',1,1,1,0,0,0)", source, service, project, service, host)
	checkMonitorCatalog(t, q, service, source, project, host, call, data)
	metrics := func() object { return data(call("GET", "service-monitor-queues", nil, 200)) }
	before := metrics()
	put("update service_log_sources set lease_until=?,succeeded_at=? where id=?", at+60000, at-1000, source)
	sourcePath := "projects/" + project + "/services/" + service + "/logs/sources"
	refresh := "projects/" + project + "/services/" + service + "/logs/refresh"
	call("POST", refresh, object{"sourceIds": []string{source, source}}, 400)
	call("POST", refresh, object{"sourceIds": []string{source, uuid.NewString()}}, 400)
	call("POST", "projects/"+uuid.NewString()+"/services/"+service+"/logs/refresh", nil, 404)
	projectSources := data(call("GET", sourcePath, nil, 200))
	monitorSources := data(call("GET", "service-monitors/"+service+"/logs/sources", nil, 200))
	if encode(projectSources) != encode(monitorSources) || projectSources["maxEntriesPerSource"] != float64(5000) {
		t.Fatal(projectSources, monitorSources)
	}
	foundSource := false
	for _, v := range items(projectSources["items"]) {
		item := obj(v)
		if item["id"] == source {
			foundSource = item["status"] == "COLLECTING" && item["enabled"] == true && item["removed"] == false && item["lastSuccessAt"] == float64(at-1000)
		}
	}
	if !foundSource {
		t.Fatal(projectSources)
	}
	call("GET", "projects/"+uuid.NewString()+"/services/"+service+"/logs/sources", nil, 404)
	after := metrics()
	if obj(before["logs"])["dueCount"].(float64)-obj(after["logs"])["dueCount"].(float64) != 1 || obj(after["logs"])["ageP95Ms"] == nil ||
		obj(before["state"])["sources"] != obj(after["state"])["sources"] {
		t.Fatal(before, after)
	}
	put("update service_log_sources set lease_until=0,succeeded_at=null where id=?", source)
	checkIncidentClaims(t, q, source, call, data)
	checkServiceOutage(t, q, host, project, service, call, data)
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
	if e := q.row("select id from operations_notices where read_at is null and user_id=(select created_by from projects where id=?) order by id limit 1", project).Scan(&notice); e != nil {
		t.Fatal(e)
	}
	pref := object{"email": "Ops@example.test", "emailEnabled": true, "minimumLevel": "WARNING"}
	if got := data(call("PUT", "notifications/preferences", pref, 200)); got["email"] != "ops@example.test" {
		t.Fatal(got)
	}
	sub := object{"projectId": project, "stage": "DEPLOY"}
	call("PUT", "notifications/subscriptions", object{"subscriptions": []object{sub, sub}}, 200)
	call("PUT", "notifications/subscriptions", object{"subscriptions": []object{{"projectId": uuid.NewString(), "stage": "DEPLOY"}}}, 400)
	if got := data(call("GET", "notifications/subscriptions", nil, 200)); len(items(got["subscriptions"])) != 1 {
		t.Fatal("subscription replacement did not roll back", got)
	}
	list := func(filter string) object { return data(call("GET", "notifications?"+filter, nil, 200)) }
	pageNotices := list("unread=true")
	found := false
	for _, item := range items(pageNotices["items"]) {
		if obj(item)["id"] == notice && obj(item)["stage"] == "OPERATIONS" {
			found = true
		}
	}
	if !found || pageNotices["unreadCount"] != n {
		t.Fatal("missing unread operations receipt", pageNotices)
	}
	call("GET", "notifications?level=invalid", nil, 400)
	if len(items(list("projectId=" + uuid.NewString())["items"])) != 0 {
		t.Fatal("returned another project's notifications")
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
	var other int
	if e := q.row("select count(*) from operations_notices where title='告警已转交给你' and read_at is null").Scan(&other); e != nil || other != 1 {
		t.Fatal("another user's read state changed", other, e)
	}
	checkMailRecovery(t, q, project)
	checkDiscoveredBindings(t, q, host, project, service)
}
