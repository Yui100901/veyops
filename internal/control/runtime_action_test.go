package control

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func TestRuntimeActions(t *testing.T) {
	controlDatabases(t, testRuntimeActions)
}

func testRuntimeActions(t *testing.T, driver, location string) {
	var writes, unitWrites atomic.Int32
	var compose, running, removeDone, lost, deny, staged atomic.Bool
	var inspect, revokeAt atomic.Int32
	id := strings.Repeat("f", 64)
	receipt := uuid.NewString()
	f := runtimeLogFixture{container: id}
	started, release := make(chan struct{}), make(chan struct{})
	f.unitAction = func(ch ssh.Channel, cmd string) bool {
		switch {
		case cmd == inventoryUnits:
			io.WriteString(ch, "orders.service loaded active running\nVEYOPS_UNIT_FILES\n")
		case cmd == "systemctl --no-ask-password restart -- 'orders.service'":
			if unitWrites.Add(1) == 1 {
				close(started)
				select {
				case <-release:
				case <-time.After(8 * time.Second):
					t.Error("blocked restart")
				}
			}
		case cmd == "systemctl --no-ask-password stop -- 'orders.service'":
			unitWrites.Add(1)
			io.WriteString(ch.Stderr(), "private-failure")
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{1}))
			return true
		default:
			return false
		}
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
		return true
	}
	f.engineAction = func(w http.ResponseWriter, r *http.Request, path string) bool {
		base := "/containers/" + id
		switch path {
		case base + "/json":
			if inspect.Add(1) == revokeAt.Load() {
				f.revoke()
			}
			if removeDone.Load() {
				http.Error(w, `{"message":"not found"}`, 404)
				return true
			}
			status, project := "exited", ""
			if compose.Load() {
				project = "stack"
			}
			if running.Load() {
				status = "running"
			}
			name, label := "/example", ""
			if staged.Load() {
				name, label = "/veyops-next-"+receipt, receipt
			}
			fmt.Fprintf(w, `{"Id":%q,"Name":%q,"Config":{"Labels":{"com.docker.compose.project":%q,"io.veyops.recreation":%q}},"State":{"Status":%q}}`, id, name, project, label, status)
			return true
		case "/containers/json":
			if removeDone.Load() {
				io.WriteString(w, "[]")
			} else {
				fmt.Fprintf(w, `[{"Id":%q,"Names":["/example"],"State":"running","Status":"Up"}]`, id)
			}
			return true
		case base:
			if r.Method != "DELETE" || r.URL.Query().Has("force") || r.URL.Query().Has("v") {
				t.Error("unsafe removal", r.URL)
			}
			removeDone.Store(true)
		case base + "/rename":
			if r.Method != "POST" || r.URL.Query().Get("name") != "new-name" {
				t.Error("unexpected rename")
			}
		case base + "/restart", base + "/start", base + "/stop":
			if r.Method != "POST" {
				t.Error("unexpected verb", r.Method)
			}
		default:
			return false
		}
		writes.Add(1)
		switch {
		case lost.Load():
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
			} else {
				conn.Close()
			}
		case deny.Load():
			http.Error(w, `{"message":"private-failure"}`, 409)
		default:
			w.WriteHeader(204)
		}
		return true
	}
	q, r, server, token := setupRuntimeHTTP(t, driver, location, &f)
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	call := func(body object, expected int) object {
		t.Helper()
		req := httptest.NewRequest("POST", prefix+"servers/"+server+"/runtime-services/actions", strings.NewReader(encode(body)))
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var res struct{ Data object }
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || w.Code != expected || strings.Contains(w.Body.String(), "private-") {
			t.Errorf("%v got %d want %d: %s", body, w.Code, expected, w.Body.String())
		}
		return res.Data
	}
	unit := object{"requestId": uuid.NewString(), "type": "SYSTEMD", "id": "orders.service", "action": "RESTART"}
	call(unit, 403)
	put("update users set role='OPERATOR'")
	put(`insert into container_recreations(id,server_id,actor_id,engine_id,container_id,summary_json,fingerprint,status,step,cutover,message,created_at,updated_at)
		values(?,?,'user','first',?,'{}','go1:fixture','RUNNING','VERIFYING',1,'',?,?)`, receipt, server, id, now(), now())
	put("insert into service_monitors(id,name,revision,project_id,service_id) values('m','orders',1,'p','s')")
	put(`insert into service_log_sources(id,monitor_id,project_id,service_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until)
            values('l','m','p','s',?,'SYSTEMD','{"kind":"SYSTEMD_UNIT","unit":"orders.service"}',1,1,1,0,0,0)`, server)
	for _, bad := range []object{
		{"requestId": "bad", "type": "DOCKER", "id": id, "action": "START"},
		{"requestId": uuid.NewString(), "type": "SYSTEMD", "id": "--all.service", "action": "START"},
		{"requestId": uuid.NewString(), "type": "SYSTEMD", "id": "a@.service", "action": "RESTART"},
		{"requestId": uuid.NewString(), "type": "SYSTEMD", "id": "app.service", "action": "REMOVE"},
		{"requestId": uuid.NewString(), "type": "DOCKER", "id": "short", "action": "STOP"},
		{"requestId": uuid.NewString(), "type": "DOCKER", "id": id, "action": "RENAME", "newName": "bad/path"},
		{"requestId": uuid.NewString(), "type": "DOCKER", "id": id, "action": "REMOVE", "newName": "name"},
	} {
		call(bad, 400)
	}
	done := make(chan object, 1)
	go func() { done <- call(unit, 201) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("no restart dispatched")
	}
	if got := call(unit, 201); got["status"] != "PROCESSING" {
		t.Error(got)
	}
	call(object{"requestId": uuid.NewString(), "type": "SYSTEMD", "id": "orders.service", "action": "STOP"}, 409)
	close(release)
	if got := <-done; got["status"] != "SUCCEEDED" || got["observed"] != "RUNNING" {
		t.Error(got)
	}
	if got := call(unit, 201); got["status"] != "SUCCEEDED" || unitWrites.Load() != 1 {
		t.Error(got)
	}
	var links, audits int
	if err := q.row("select count(*) from runtime_change_links where operation_id=? and location_id='l' and service_id='s' and project_id='p'", unit["requestId"]).Scan(&links); err != nil || links != 1 {
		t.Fatal(links, err)
	}
	if err := q.row("select count(*) from audit_logs where action like 'runtime_service.%'").Scan(&audits); err != nil || audits != 2 {
		t.Fatal(audits, err)
	}
	unit["action"] = "STOP"
	call(unit, 409)
	unit["requestId"] = uuid.NewString()
	if got := call(unit, 201); got["status"] != "FAILED" {
		t.Fatal(got)
	}
	docker := func(action string) object {
		b := object{"requestId": uuid.NewString(), "type": "DOCKER", "id": id, "action": action}
		if action == "RENAME" {
			b["newName"] = "new-name"
		}
		return b
	}
	// The systemd action above was admitted on this server. The stopped
	// backup and candidate of an open replacement must both stay intact.
	call(docker("REMOVE"), 409)
	other := strings.Repeat("e", 64)
	put("update container_recreations set status='RESTORING',container_id=?,candidate_id=?", other, id)
	call(docker("START"), 409)
	put("update container_recreations set status='NEEDS_RECOVERY'")
	call(docker("RENAME"), 409)
	// The candidate exists in Docker but its ID is not journaled yet.
	put("update container_recreations set status='RUNNING',step='CREATING',candidate_id=null")
	staged.Store(true)
	call(docker("RESTART"), 409)
	staged.Store(false)
	if writes.Load() != 0 || removeDone.Load() {
		t.Fatal("mutated a container during replacement")
	}
	// An unrelated replica on the same daemon and the same ID on a different
	// daemon must not block the operations below.
	put(`insert into container_recreations(id,server_id,actor_id,engine_id,container_id,summary_json,fingerprint,status,step,cutover,message,created_at,updated_at)
		values(?,?,'user','elsewhere',?,'{}','go1:fixture','RUNNING','VERIFYING',1,'',?,?)`, uuid.NewString(), server, id, now(), now())
	compose.Store(true)
	call(docker("REMOVE"), 409)
	call(docker("RENAME"), 409)
	compose.Store(false)
	running.Store(true)
	if got := call(docker("REMOVE"), 201); got["status"] != "FAILED" {
		t.Fatal(got)
	}
	running.Store(false)
	f.replace.Store(true)
	if got := call(docker("START"), 201); got["status"] != "FAILED" || got["observed"] != "UNAVAILABLE" || writes.Load() != 0 {
		t.Fatal(got, writes.Load())
	}
	f.replace.Store(false)
	// Losing the actor grant after admission but before the write stops dispatch.
	revokeAt.Store(inspect.Load() + 2)
	b := docker("RESTART")
	call(b, 401)
	put("update auth_sessions set revoked_at=null")
	if got := call(b, 201); got["status"] != "FAILED" || writes.Load() != 0 {
		t.Fatal(got)
	}
	deny.Store(true)
	if got := call(docker("STOP"), 201); got["status"] != "FAILED" {
		t.Fatal(got)
	}
	deny.Store(false)
	lost.Store(true)
	lostRequest := docker("RESTART")
	for range 2 {
		if got := call(lostRequest, 201); got["status"] != "UNCERTAIN" || got["observed"] != "RUNNING" || writes.Load() != 2 {
			t.Fatal(got, writes.Load())
		}
	}
	lost.Store(false)
	for _, action := range []string{"START", "STOP", "RENAME", "REMOVE"} {
		b := docker(action)
		got := call(b, 201)
		if got["status"] != "SUCCEEDED" || got["engine_id"] != "first" || (action == "REMOVE" && got["observed"] != "MISSING") {
			t.Fatal(action, got)
		}
		before := inspect.Load()
		if replay := call(b, 201); replay["status"] != "SUCCEEDED" || inspect.Load() != before {
			t.Fatal(replay)
		}
		if action == "RENAME" {
			b["newName"] = "other"
			call(b, 409)
		}
	}
	if writes.Load() != 6 {
		t.Fatal("duplicate or missing write", writes.Load())
	}
}
