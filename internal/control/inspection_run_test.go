package control

import (
	"net"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

// Exercise the production HTTP routes and a pinned, authenticated SSH fixture.
func checkManualInspections(t *testing.T, q *request, online string, kernel *atomic.Int32, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	group, offline, third := uuid.NewString(), uuid.NewString(), uuid.NewString()
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	for _, id := range []string{offline, third} {
		exec("insert into servers(id,name,host,port,username,credential_id,host_key_fingerprint,created_at,updated_at) select ?,?,host,?,username,credential_id,host_key_fingerprint,0,0 from servers where id=?", id, id, port, online)
	}
	exec("insert into server_groups(id,name,created_at) values(?,'inspection fixture',0)", group)
	for _, id := range []string{online, offline, third} {
		exec("insert into server_group_members(group_id,server_id,created_at) values(?,?,0)", group, id)
	}
	compare := "servers/configuration/compare"
	call("POST", compare, object{"baselineId": online, "comparisonId": online}, 400)
	call("POST", compare, object{"baselineId": online, "comparisonId": uuid.NewString()}, 404)
	result := data(call("POST", compare, object{"baselineId": offline, "comparisonId": online}, 201))
	left, right := obj(result["baseline"]), obj(result["comparison"])
	rows := items(result["rows"])
	if left["id"] != offline || left["collectedAt"] != nil || left["status"] != "UNAVAILABLE" || right["id"] != online || right["status"] != "OK" || right["collectedAt"] == nil || len(rows) != 9 || at(rows[1], "comparison") != "6.1" || at(rows[1], "baseline") != nil || at(rows[1], "status") != "UNKNOWN" {
		t.Fatal(result)
	}
	var audits int
	if err := q.row("select count(*) from audit_logs where action='server.configuration.compare' and resource_id=?", offline).Scan(&audits); err != nil || audits != 1 {
		t.Fatal(audits, err)
	}
	path := "configuration-inspections"
	first := data(call("POST", path, object{"groupId": group, "referenceServerId": online, "fields": []string{"kernel", "architecture"}}, 201))
	data(call("POST", path+"/baselines/"+group, object{"reportId": first["id"], "referenceServerId": online, "confirmed": true, "expectedVersion": 0, "fields": []string{"kernel", "architecture"}}, 201))
	kernel.Store(2)
	for _, selection := range []object{{"groupId": group}, {"groupId": group, "serverIds": []string{offline, online}}} {
		selection["expectedBaselineVersion"] = 1
		r := data(call("POST", path, selection, 201))
		wanted := 3
		if selection["serverIds"] != nil {
			wanted = 2
		}
		hosts := items(r["hosts"])
		if len(hosts) != wanted || r["baselineVersion"] != float64(1) || obj(r["counts"])["DRIFT"] != float64(1) {
			t.Fatal("scope or baseline", r)
		}
		for _, v := range hosts {
			h := obj(v)
			fields := items(h["fields"])
			if h["serverId"] == online {
				if len(fields) != 2 || at(fields[0], "actual") != "6.2" || at(fields[0], "expected") != "6.1" || at(fields[0], "status") != "DIFFERENT" || at(fields[1], "status") != "EQUAL" {
					t.Fatal("online evidence", h)
				}
			} else if h["sampleStatus"] != "UNAVAILABLE" || field(h, "reason") == "" || at(fields[0], "actual") != nil {
				t.Fatal("offline evidence", h)
			}
		}
		stored := data(call("GET", path+"/"+field(r, "id"), nil, 200))
		if encode(stored) != encode(r) {
			t.Fatal("stored report differs")
		}
	}
	call("POST", path, object{"groupId": group, "expectedBaselineVersion": 0}, 409)
	call("POST", path, object{"groupId": group, "serverIds": []string{online, uuid.NewString()}}, 400)
	call("PATCH", path+"/baselines/"+group+"/schedule", object{"expectedVersion": 1, "expectedIntervalMinutes": nil, "intervalMinutes": 1}, 200)
	setDue := func() int64 {
		at := now() - 1000
		exec("update configuration_baselines set next_at=? where group_id=? and current_version=1", at, group)
		return at
	}
	exec("update servers set automatic_execution_credential_nonce=(select nonce from credentials where id=servers.credential_id) where id=?", online)
	due := setDue()
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- q.api.SampleDueConfigurations(t.Context(), now()) }()
	}
	for range 2 {
		if e := <-results; e != nil {
			t.Fatal(e)
		}
	}
	scheduled := func() []object {
		rows, err := q.rows("select report_json from configuration_inspections where group_id=? order by created_at,id", group)
		if err != nil {
			t.Fatal(err)
		}
		var reports []object
		for _, r := range rows {
			report, err := parseObject(r["report_json"])
			if err != nil {
				t.Fatal(err)
			}
			if report["source"] == "SCHEDULED" {
				reports = append(reports, report)
			}
		}
		return reports
	}
	reports := scheduled()
	if len(reports) != 1 || obj(reports[0]["counts"])["DRIFT"] != float64(1) {
		t.Fatal("scheduled slot duplicate or wrong grants", reports)
	}
	var next int64
	if e = q.row("select next_at from configuration_baselines where group_id=? and current_version=1", group).Scan(&next); e != nil || next != due+60000 {
		t.Fatal(next, e)
	}
	exec("update servers set automatic_execution_credential_nonce=null where id=?", online)
	setDue()
	if e = q.api.SampleDueConfigurations(t.Context(), now()); e != nil {
		t.Fatal(e)
	}
	reports = scheduled()
	if len(reports) != 2 || obj(reports[1]["counts"])["UNKNOWN"] != float64(3) {
		t.Fatal("revoked grant returned facts", reports)
	}

}
