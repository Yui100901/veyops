package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestRegisteredRecreation(t *testing.T) {
	controlDatabases(t, testRegisteredRecreation)
}

func testRegisteredRecreation(t *testing.T, driver, location string) {
	// Exercise the real HTTP handlers, SSH forwarding and SDK against a local
	// protocol fixture. No Docker daemon, production credentials or host writes.
	old, fresh := strings.Repeat("a", 64), strings.Repeat("b", 64)
	image := "sha256:" + strings.Repeat("c", 64)
	var mu sync.Mutex
	names := map[string]string{old: "shop"}
	var replaced, refused atomic.Bool
	var creates atomic.Int32
	var operation string
	f := runtimeLogFixture{container: old}
	f.engineAction = func(w http.ResponseWriter, r *http.Request, path string) bool {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case path == "/_ping" || path == "/info":
			return false
		case path == "/containers/json":
			var list []object
			for id, name := range names {
				list = append(list, object{"Id": id, "Names": []string{"/" + name}, "State": "exited", "Labels": object{"io.veyops.service": "orders"}})
			}
			json.NewEncoder(w).Encode(list)
		case path == "/volumes/data":
			fmt.Fprint(w, `{"Name":"data","Driver":"local","Scope":"local"}`)
		case path == "/networks/net-id":
			fmt.Fprint(w, `{"Name":"front","Id":"net-id"}`)
		case path == "/images/"+image+"/json":
			fmt.Fprintf(w, `{"Id":%q,"Os":"linux","Config":{}}`, image)
		case path == "/images/shop:stable/json":
			fmt.Fprintf(w, `{"Id":"sha256:%s","Os":"linux"}`, fresh)
		case strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
			name, ok := names[id]
			if !ok {
				http.Error(w, `{"message":"not found"}`, 404)
				return true
			}
			if replaced.Load() {
				id = fresh
			}
			fmt.Fprintf(w, `{"Id":%q,"Name":%q,"Image":%q,"State":{"Status":"exited"},
				"Config":{"Image":"shop:stable","Env":["TOKEN=private-secret"],"Labels":{"io.veyops.service":"orders","io.veyops.recreation":%q}},
				"HostConfig":{"RestartPolicy":{"Name":"no"},"PortBindings":{"80/tcp":[{"HostPort":"18080"}]}},
				"Mounts":[{"Type":"volume","Name":"data","Destination":"/data","RW":true}],
				"NetworkSettings":{"Networks":{"front":{"NetworkID":"net-id"}}}}`, id, "/"+name, image, map[bool]string{true: operation}[id == fresh])
		case path == "/containers/create" && r.Method == "POST":
			creates.Add(1)
			if refused.Load() {
				http.Error(w, `{"message":"private-refusal"}`, 409)
				return true
			}
			var create struct {
				Image      string
				Labels     map[string]string
				HostConfig struct {
					Mounts []struct {
						Source, Target string
						VolumeOptions  struct{ NoCopy bool }
					}
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&create); err != nil {
				t.Error(err)
			}
			mounts := create.HostConfig.Mounts
			if create.Image != image || len(mounts) != 1 || mounts[0].Source != "data" || mounts[0].Target != "/data" || !mounts[0].VolumeOptions.NoCopy || create.Labels["io.veyops.service"] != "orders" {
				t.Errorf("lost image, service or volume identity: %+v", create)
			}
			operation = create.Labels["io.veyops.recreation"]
			names[fresh] = r.URL.Query().Get("name")
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"Id":%q}`, fresh)
		case r.Method == "POST" && (path == "/containers/"+old+"/rename" || path == "/containers/"+fresh+"/rename"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/rename")
			names[id] = r.URL.Query().Get("name")
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected engine request %s %s", r.Method, path)
			http.Error(w, `{"message":"unexpected"}`, 500)
		}
		return true
	}
	q, inventory, server, token := setupRuntimeHTTP(t, driver, location, &f)
	router := chi.NewRouter()
	q.api.Register(router, map[string]bool{"container-recreation": true}, "test")
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	put("insert into service_monitors(id,name,runtime_name,revision,project_id,service_id) values('m','orders','orders',1,'p','s')")
	put(`insert into service_log_sources(id,monitor_id,project_id,service_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until)
		values('loc','m','p','s',?,'DOCKER','{"kind":"RUNTIME_NAME"}',1,1,0,0,1234,0)`, server)
	put(`insert into service_log_entries(id,source_id,instance_id,instance_name,at,stream,message) values('history','loc',?,'shop',1,'stdout','saved')`, old)
	call := func(path string, body object, expected int) any {
		t.Helper()
		var handler http.Handler = router
		if strings.HasPrefix(path, "runtime-services") {
			handler = inventory
		}
		method, text := "GET", ""
		if body != nil {
			method, text = "POST", encode(body)
		}
		req := httptest.NewRequest(method, prefix+"servers/"+server+"/"+path, strings.NewReader(text))
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != expected || strings.Contains(w.Body.String(), "private-") {
			t.Fatalf("%s %d want %d: %s", path, w.Code, expected, w.Body.String())
		}
		var response struct{ Data any }
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response.Data
	}
	binding := func(expected string) string {
		t.Helper()
		links := map[string]string{}
		for _, v := range call("runtime-services?type=DOCKER", nil, 200).(object)["items"].([]any) {
			item := v.(object)
			for _, entry := range item["associations"].([]any) {
				assoc := entry.(object)
				if assoc["locationId"] == "loc" {
					links[field(item, "id")] = field(assoc, "binding")
				}
			}
		}
		if len(links) != 1 || links[expected] == "" {
			t.Fatal("wrong service association", links)
		}
		return links[expected]
	}
	const base = "container-recreations"
	preview := func() string {
		t.Helper()
		receipt := call(base+"/preview", object{"containerId": old, "binding": binding(old)}, 201).(object)
		summary := receipt["summary"].(object)
		if summary["targetImage"] != image || summary["locationId"] != "loc" || field(summary, "tagWarning") == "" || len(summary["mounts"].([]any)) != 1 {
			t.Fatal(summary)
		}
		return base + "/" + field(receipt, "id") + "/execute"
	}
	call(base+"/preview", object{"containerId": old, "binding": binding(old)}, 403)
	put("update users set role='OPERATOR'")
	call(base+"/preview", object{"containerId": old, "binding": binding(old), "image": image}, 400)
	stale := preview()
	put("update service_monitors set revision=2")
	call(stale, object{}, 409)
	if creates.Load() != 0 {
		t.Fatal("preview or stale confirmation changed engine")
	}
	run := func(path string, revoke bool) object {
		t.Helper()
		for range 2 {
			call(path, object{}, 201)
		}
		job, err := q.api.ClaimReplacement(t.Context())
		if err != nil || job == nil {
			t.Fatal("no job", err)
		}
		if revoke {
			put("update users set role='VIEWER'")
		}
		job(t.Context())
		if revoke {
			put("update users set role='OPERATOR'")
		}
		if duplicate, err := q.api.ClaimReplacement(t.Context()); err != nil || duplicate != nil {
			t.Fatal("duplicate job or unintended recovery", err)
		}
		return call(path, object{}, 201).(object)
	}
	if got := run(preview(), true); got["status"] != "FAILED" || creates.Load() != 0 {
		t.Fatal("revoked actor", got)
	}
	stale = preview()
	replaced.Store(true)
	if got := run(stale, false); got["status"] != "FAILED" || creates.Load() != 0 {
		t.Fatal("replaced target", got)
	}
	replaced.Store(false)
	refused.Store(true)
	if got := run(preview(), false); got["status"] != "FAILED" || creates.Load() != 1 {
		t.Fatal("create failure", got)
	}
	refused.Store(false)
	// An in-flight action blocks confirmation, leaving the same preview
	// usable after the action expires. A sibling replica is independent.
	pending := preview()
	put(`insert into runtime_operations(id,actor_id,server_id,instance_id,name,type,action,engine_id,status,created_at)
		values('active','user',?,?,'shop','DOCKER','RESTART','first','PROCESSING',?),
		      ('other','user',?,?,'shop2','DOCKER','RESTART','first','PROCESSING',?)`,
		server, old, now(), server, strings.Repeat("d", 64), now())
	call(pending, object{}, 409)
	put("update runtime_operations set created_at=? where id='active'", runtimeOperationCutoff()-1)
	if got := run(pending, false); got["status"] != "SUCCEEDED" || got["candidateId"] != fresh || creates.Load() != 2 {
		t.Fatal("replacement", got)
	}
	binding(fresh)
	if len(call(base+"?locationId=loc", nil, 200).([]any)) != 4 || len(call(base+"?locationId=other", nil, 200).([]any)) != 0 {
		t.Fatal("history scope")
	}
	var count int
	if err := q.row("select count(*) from service_log_entries e join service_log_sources l on e.source_id=l.id where e.instance_id=? and l.id='loc' and l.next_at=0", old).Scan(&count); err != nil || count != 1 {
		t.Fatal("lost log history or refresh", err)
	}
}
