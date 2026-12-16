package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestRegisteredRuntimeBinding(t *testing.T) {
	controlDatabases(t, testRegisteredRuntimeBinding)
}

func testRegisteredRuntimeBinding(t *testing.T, driver, location string) {
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	var writes atomic.Int32
	fixture := runtimeLogFixture{container: first}
	fixture.engineAction = func(w http.ResponseWriter, r *http.Request, path string) bool {
		switch path {
		case "/containers/json":
			fmt.Fprintf(w, `[{"Id":%q,"Names":["/api"],"State":"running","Labels":{"io.veyops.service":"orders"}},
			{"Id":%q,"Names":["/api2"],"State":"running","Labels":{"io.veyops.service":"orders"}}]`, first, second)
		case "/containers/" + second + "/json":
			fmt.Fprintf(w, `{"Id":%q,"Name":"/api2","Config":{"Labels":{"io.veyops.service":"orders"}}}`, second)
		case "/containers/" + second + "/restart":
			writes.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			return false
		}
		return true
	}
	q, r, server, token := setupRuntimeHTTP(t, driver, location, &fixture)
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	put("insert into service_monitors(id,name,runtime_name,revision,project_id,service_id) values('m','orders','orders',1,'p','s')")
	put("insert into service_monitors(id,name,revision) values('manual','independent',1)")
	put(`insert into service_log_sources(id,monitor_id,project_id,service_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until)
		values('one','m','p','s',?,'DOCKER','{"kind":"RUNTIME_NAME"}',1,1,0,0,0,0),
		('two','manual',null,null,?,'DOCKER','{"kind":"CONTAINER_NAME","name":"api"}',0,0,0,0,0,0)`, server, server)
	call := func(path string, body object, status int) any {
		t.Helper()
		method, text := "GET", ""
		if body != nil {
			method, text = "POST", encode(body)
		}
		req := httptest.NewRequest(method, prefix+"servers/"+server+"/runtime-services"+path, strings.NewReader(text))
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		if res.Code != status || strings.Contains(res.Body.String(), "private-") {
			t.Fatalf("%s: %d want %d: %s", path, res.Code, status, res.Body.String())
		}
		var envelope struct{ Data any }
		if err := json.Unmarshal(res.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		return envelope.Data
	}
	bindings := map[string]string{}
	for _, v := range call("?type=DOCKER", nil, 200).(object)["items"].([]any) {
		item := v.(object)
		for _, entry := range item["associations"].([]any) {
			assoc := entry.(object)
			bindings[field(item, "id")+field(assoc, "locationId")] = field(assoc, "binding")
		}
	}
	a, b, manual := bindings[first+"one"], bindings[second+"one"], bindings[first+"two"]
	if a == b || a == manual || len(a) != 64 || len(b) != 64 || len(manual) != 64 {
		t.Fatal(bindings)
	}
	logs := "/logs?type=DOCKER&id=" + first + "&binding="
	call(logs+b, nil, 409)
	call(logs+a, nil, 200)
	call(logs+manual, nil, 200)
	if fixture.dockerReads.Load() != 1 {
		t.Fatal("mismatched or duplicate read")
	}
	request := object{"requestId": uuid.NewString(), "type": "DOCKER", "action": "RESTART", "id": second, "binding": b}
	call("/actions", request, 403)
	put("update users set role='OPERATOR'")
	request["binding"] = a
	call("/actions", request, 409)
	request["binding"] = b
	for range 2 {
		if got := call("/actions", request, 201).(object); got["status"] != "SUCCEEDED" || got["instance_id"] != second {
			t.Fatal(got)
		}
	}
	if len(call("/actions?locationId=one", nil, 200).([]any)) != 1 || len(call("/actions?locationId=two", nil, 200).([]any)) != 0 {
		t.Fatal("operation outside selected location")
	}
	put("update service_monitors set revision=revision+1 where id='m'")
	call(logs+a, nil, 409)
	call(logs+manual, nil, 200)
	request["requestId"] = uuid.NewString()
	call("/actions", request, 409)
	if writes.Load() != 1 {
		t.Fatalf("wrong replica or duplicate dispatch: %d", writes.Load())
	}
}
