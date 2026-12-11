package control

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func testRuntimeOperations(t *testing.T, q *request, server, user string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := "servers/" + server + "/runtime-services/actions"
	other := uuid.NewString()
	exec("insert into servers(id,name,host,username,created_at,updated_at) values(?,'history fixture','other','ops',0,0)", other)
	id := func(n int) string { return fmt.Sprintf("df3dead0-cc34-4072-8785-%012d", n) }
	put := func(host string, n int, at int64, status string) {
		t.Helper()
		exec(`insert into runtime_operations(id,server_id,actor_id,type,instance_id,name,action,status,observed,observed_at,created_at,engine_id)
		values(?,?,?,'DOCKER',?,'web','RESTART',?,'RUNNING',42,?,'engine')`, id(n), host, user, id(n), status, at)
	}
	at := now()
	for n := 1; n <= 21; n++ {
		put(server, n, at-200000, "SUCCESS")
	}
	put(server, 22, at-160000, "PROCESSING")
	put(server, 23, at, "PROCESSING")
	put(other, 24, at-160000, "PROCESSING")
	call("GET", path+"/invalid", nil, 400)
	call("GET", "servers/invalid/runtime-services/actions", nil, 400)
	var list struct{ Data []object }
	if err := json.Unmarshal(call("GET", path, nil, 200).Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Data) != 20 || list.Data[0]["id"] != id(23) || list.Data[0]["status"] != "PROCESSING" || list.Data[1]["status"] != "UNCERTAIN" || list.Data[19]["id"] != id(4) {
		t.Fatal(list)
	}
	item := data(call("GET", path+"/"+id(22), nil, 200))
	if item["status"] != "UNCERTAIN" || item["server_id"] != server || item["actor_id"] != user || item["observed"] != "RUNNING" || item["observed_at"] != float64(42) || item["engine_id"] != "engine" {
		t.Fatal(item)
	}
	call("GET", path+"/"+id(24), nil, 404)
	call("POST", path+"/"+id(24)+"/check", nil, 404)
	exec("update runtime_operations set engine_id=null where id=?", id(22))
	checked := data(call("POST", path+"/"+id(22)+"/check", nil, 201))
	if checked["observed"] != "UNAVAILABLE" || checked["status"] != "UNCERTAIN" || checked["observed_at"].(float64) <= 42 {
		t.Fatal(checked)
	}
	var status string
	if err := q.row("select status from runtime_operations where id=?", id(24)).Scan(&status); err != nil || status != "PROCESSING" {
		t.Fatal(status, err)
	}
	exec("delete from runtime_operations where server_id in (?,?)", server, other)
	exec("delete from servers where id=?", other)
}
