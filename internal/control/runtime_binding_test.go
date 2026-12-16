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
			fmt.Fprintf(w, `{"Id":%q,"Name":"/api2","Image":"sha256:%s",
				"Config":{"Image":"shop:v2","Env":["TOKEN=private-token","MODE=private-value\\nsecret"],"Cmd":["serve","private-argument"],"Entrypoint":["/bin/tool"],"Labels":{"io.veyops.service":"orders","secret":"private-label"}},
				"HostConfig":{"RestartPolicy":{"Name":"on-failure","MaximumRetryCount":3},"PortBindings":{"8080/tcp":[{"HostPort":"18080"}]},"NetworkMode":"shop-net"},
				"Mounts":[{"Type":"volume","Name":"data","Destination":"/data","RW":false},{"Type":"bind","Source":"/srv/team's $dir","Destination":"/files","RW":true}],
				"NetworkSettings":{"Networks":{"shop-net":{}}}}`, second, first)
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
	config := "/container-config?ids=" + second + "&binding="
	call(config+a, nil, 409)
	call(config+"invalid", nil, 400)
	report := call(config+b, nil, 200).(object)
	for _, target := range []string{"run", "compose"} {
		text := field(report, target)
		for _, want := range []string{"18080:8080", "data:/data:ro", "shop-net", "on-failure:3", "sha256:" + first, "TOKEN"} {
			if !strings.Contains(text, want) {
				t.Fatalf("%s lacks %s: %s", target, want, text)
			}
		}
	}
	if !strings.Contains(field(report, "run"), `team'"'"'s $dir`) || !strings.Contains(field(report, "compose"), "$$dir") {
		t.Fatal("mount quoting", report)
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
	call(config+b, nil, 409)
	call(logs+manual, nil, 200)
	request["requestId"] = uuid.NewString()
	call("/actions", request, 409)
	if writes.Load() != 1 {
		t.Fatalf("wrong replica or duplicate dispatch: %d", writes.Load())
	}
}
