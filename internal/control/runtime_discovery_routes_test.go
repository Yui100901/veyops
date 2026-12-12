package control

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func checkDiscoveryRoutes(t *testing.T, q *request, host, project, service string, call func(string, string, object, int) *httptest.ResponseRecorder) {
	t.Helper()
	exec := func(s string, args ...any) {
		t.Helper()
		if _, err := q.exec(s, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := "service-monitors/" + service + "/discovery"
	retry := path + "/" + host + "/retry"
	exec("insert into service_runtime_discovery(service_id,server_id,revision,attempts,next_at,suppressed,last_error) values(?,?,7,3,123,0,'fixture')", service, host)
	list := func() []object {
		var reply struct{ Data []object }
		if err := json.Unmarshal(call("GET", path, nil, 200).Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		return reply.Data
	}
	if rows := list(); len(rows) != 1 || rows[0]["serverId"] != host || rows[0]["message"] != "fixture" || rows[0]["nextAt"] != float64(123) {
		t.Fatal(rows)
	}
	exec("update projects set deleted_at=1 where id=?", project)
	if rows := list(); len(rows) != 0 {
		t.Fatal(rows)
	}
	call("POST", retry, nil, 404)
	exec("update projects set deleted_at=null where id=?", project)
	exec("update service_runtime_discovery set suppressed=1 where service_id=? and server_id=?", service, host)
	call("POST", retry, nil, 404)
	exec("update service_runtime_discovery set suppressed=0 where service_id=? and server_id=?", service, host)
	call("POST", retry, nil, 201)
	call("POST", retry, nil, 404)
	var revision, attempts, stamp int64
	if err := q.row("select revision,attempts,next_at from service_runtime_discovery where service_id=? and server_id=?", service, host).Scan(&revision, &attempts, &stamp); err != nil || revision != 8 || attempts != 0 || stamp <= 123 {
		t.Fatal(revision, attempts, stamp, err)
	}
	if rows := list(); len(rows) != 0 {
		t.Fatal(rows)
	}
	exec("delete from service_runtime_discovery where service_id=? and server_id=?", service, host)
}
