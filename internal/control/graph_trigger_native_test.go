package control

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type ruleFixture struct {
	q                            *request
	router                       http.Handler
	project, base, server, token string
	def                          object
}

func newRuleFixture(t *testing.T, driver, location string) *ruleFixture {
	t.Helper()
	db, err := store.Open(t.Context(), driver, location, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	api := New(db, false)
	api.Vault, err = secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.Register(router, map[string]bool{"execution-graphs": true}, "fixture")
	p, s, cred := uuid.NewString(), uuid.NewString(), uuid.NewString()
	f := &ruleFixture{q: &request{api: api, Request: httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)}, router: router, project: p, base: "projects/" + p + "/execution-graph/triggers", server: s, token: strings.Repeat("c", 64)}
	f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at) values('u','admin','x','ADMIN',0,0)")
	f.put(t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,0)", tokenHash(f.token), now()+600000)
	f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'p','trigger-test','u',0,0)", p)
	f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'test','SSH_PASSWORD','x','ssh-token','x','u',0,0)", cred)
	f.put(t, "insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'test','127.0.0.1','fixture',?,?,0,0)", s, cred, strings.Repeat("a", 64))
	def, err := parseObject(`{"canvas":{"model":"FLOW_V2"},"flows":[{"id":"start","name":"Build","model":"FLOW_V2","nodes":[
 {"id":"start","name":"Start","type":"START","start":{"execution":{"serverId":"` + s + `"}}},
 {"id":"log","type":"LOG","name":"Write","message":"hi"},{"id":"end","name":"End","type":"END"}],
 "edges":[{"from":"start","to":"log"},{"from":"log","to":"end"}]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	second, err := parseObject(strings.ReplaceAll(encode(items(def["flows"])[0]), ":\"start\"", ":\"second\""))
	if err != nil {
		t.Fatal(err)
	}
	def["flows"] = append(items(def["flows"]), second)
	f.def = def
	f.put(t, "insert into execution_graphs(id,project_id,revision,draft_json,published_version,created_at,updated_at) values(?,?,1,?,1,0,0)", p, p, encode(def))
	f.put(t, "insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,1,1,?,0,'u')", uuid.NewString(), p, encode(def))
	return f
}

func (f *ruleFixture) put(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.q.exec(query, args...); err != nil {
		t.Fatal(err)
	}
}
func (f *ruleFixture) count(t *testing.T, query string, want int, args ...any) {
	t.Helper()
	var n int
	if err := f.q.row("select count(*) from "+query, args...).Scan(&n); err != nil || n != want {
		t.Fatalf("%s count %d, want %d: %v", query, n, want, err)
	}
}
func (f *ruleFixture) call(t *testing.T, method, path string, b object, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(t.Context(), method, prefix+path, strings.NewReader(encode(b)))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if headers == nil {
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: f.token})
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}
func ruleResponse(t *testing.T, w *httptest.ResponseRecorder, status int) object {
	t.Helper()
	var v struct{ Data object }
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &v) != nil {
		t.Fatalf("status=%d expected=%d: %s", w.Code, status, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "credentialNonce") || strings.Contains(w.Body.String(), "planPin") {
		t.Fatal("internal rule fields exposed")
	}
	return v.Data
}
func (f *ruleFixture) post(t *testing.T, path string, b object, status int) object {
	t.Helper()
	return ruleResponse(t, f.call(t, "POST", f.base+path, b, nil), status)
}
func signedHook(key, secret string, b object, stamp int64) map[string]string {
	ts := strconv.FormatInt(stamp, 10)
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprint(mac, ts+"."+key+"."+encode(b))
	return map[string]string{"X-Veyops-Signature": fmt.Sprintf("sha256=%x", mac.Sum(nil)), "X-Veyops-Timestamp": ts, "X-Veyops-Delivery": key}
}

func TestNativeGraphTriggers(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		input := object{"name": "API", "flowId": "start", "kind": "API", "enabled": true, "version": 1}
		if out := f.post(t, "/preflight", input, 200); out["eligible"] != true {
			t.Fatal(out)
		}
		f.count(t, "execution_graph_triggers", 0)
		f.put(t, "update users set role='OPERATOR' where id='u'")
		f.post(t, "", input, 403)
		f.put(t, "update users set role='ADMIN' where id='u'")
		id := field(f.post(t, "", input, 201), "id")
		invoke := "/" + id + "/invoke"
		var wg sync.WaitGroup
		queue := make(chan *httptest.ResponseRecorder, 3)
		b := object{"eventId": "business-1", "inputValue": "qa"}
		for range 3 {
			wg.Go(func() { queue <- f.call(t, "POST", f.base+invoke, b, nil) })
		}
		wg.Wait()
		close(queue)
		run := ""
		for w := range queue {
			out := ruleResponse(t, w, 202)
			if out["status"] != "QUEUED" || field(out, "runId") == "" || run != "" && out["runId"] != run {
				t.Fatal(out)
			}
			run = field(out, "runId")
		}
		f.count(t, "execution_flow_runs where trigger_type='API'", 1)
		f.count(t, "execution_graph_trigger_event_runs", 1)
		f.post(t, invoke, object{"eventId": "business-1", "inputValue": "changed"}, 409)
		f.put(t, "update credentials set nonce='drift' where name='test'")
		if out := f.post(t, invoke, object{"eventId": "business-2"}, 202); out["status"] != "REJECTED" {
			t.Fatal(out)
		}
		f.count(t, "execution_flow_runs", 1)
		f.put(t, "update credentials set nonce='ssh-token' where name='test'")
		input["enabled"] = false
		ruleResponse(t, f.call(t, "PATCH", f.base+"/"+id, input, nil), 200)
		f.post(t, invoke, b, 404)
		hook := f.post(t, "", object{"kind": "WEBHOOK", "flowId": "start", "name": "Signed", "enabled": true, "webhookProtocol": "SIGNED", "refPrefix": "refs/heads/"}, 201)
		secret, path := field(hook, "secret"), strings.TrimPrefix(field(hook, "receivePath"), prefix)
		if secret == "" {
			t.Fatal("missing secret")
		}
		payload := object{"ref": "refs/heads/main", "commitSha": strings.Repeat("a", 40)}
		send := func(p, key string, body object, ts int64, status int) object {
			t.Helper()
			return ruleResponse(t, f.call(t, "POST", p, payload, signedHook(key, secret, body, ts)), status)
		}
		ts := time.Now().Unix()
		send(path, "bad", object{"ref": "refs/heads/other"}, ts, 401)
		send(path, "old", payload, ts-600, 401)
		if out := send(path+"/test", "test", payload, ts, 202); out["status"] != "TESTED" {
			t.Fatal(out)
		}
		f.count(t, "execution_flow_runs", 1)
		send(path, "test", payload, ts, 409)
		first := send(path, "real", payload, ts, 202)
		if first["status"] != "QUEUED" || send(path, "real", payload, ts, 202)["id"] != first["id"] {
			t.Fatal(first)
		}
		f.count(t, "execution_flow_runs where trigger_type='WEBHOOK'", 1)
		rotated := f.post(t, "/"+field(hook, "id")+"/rotate-secret", object{}, 201)
		send(path, "rotated", payload, ts, 401)
		secret = field(rotated, "secret")
		payload["ref"] = "refs/tags/v1"
		if out := send(path, "rotated", payload, ts, 202); out["status"] != "IGNORED" {
			t.Fatal(out)
		}
		f.count(t, "execution_flow_runs", 2)
	})
}

func TestNativeTriggerSchedules(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		up := object{"flowId": "second", "name": "After build", "kind": "UPSTREAM", "upstreamFlowId": "start", "enabled": true}
		f.post(t, "", up, 201)
		up["flowId"], up["upstreamFlowId"] = "start", "second"
		if out := f.post(t, "/preflight", up, 200); out["eligible"] != false {
			t.Fatal("cycle allowed", out)
		}
		f.post(t, "", up, 409)
		c := object{"flowId": "start", "name": "Cron", "kind": "CRON", "cron": "*/5 * * * *", "timeZone": "Asia/Shanghai", "enabled": true}
		if out := f.post(t, "/preflight", c, 200); len(items(out["nextTimes"])) != 3 {
			t.Fatal(out)
		}
		cron := f.post(t, "", c, 201)
		due := int64(cron["nextAt"].(float64))
		tick := func(at int64) {
			t.Helper()
			if err := f.q.api.GraphTriggerSweep()(t.Context(), at); err != nil {
				t.Fatal(err)
			}
		}
		tick(due - 1)
		f.count(t, "execution_flow_runs", 0)
		tick(due)
		tick(due)
		f.count(t, "execution_flow_runs where trigger_type='CRON' and status='SUCCESS'", 1)
		f.count(t, "execution_flow_runs where trigger_type='UPSTREAM' and status='SUCCESS'", 1)
		f.count(t, "execution_graph_trigger_events", 2)
		f.put(t, "update users set role='VIEWER' where id='u'")
		tick(due + 600000)
		f.count(t, "execution_graph_triggers where enabled=1", 0)
		f.count(t, "execution_flow_runs", 2)
	})
}

func TestNativeTriggerPublication(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		id := field(f.post(t, "", object{"kind": "API", "flowId": "start", "name": "Build", "enabled": true}, 201), "id")
		base := strings.TrimSuffix(f.base, "/triggers")
		graph := object{"canvas": object{"model": "FLOW_V2", "templates": []any{}, "endpoints": []any{object{"startId": "start", "endId": "end"}},
			"nodes": []any{object{"id": "start", "name": "Build changed", "type": "START", "start": object{"execution": object{"serverIds": []string{f.server}}}}, object{"id": "end", "name": "End", "type": "END"}},
			"edges": []any{object{"from": "start", "to": "end"}}}, "flows": []any{}}
		f.put(t, "update execution_graphs set draft_json=?,revision=2 where project_id=?", encode(graph), f.project)
		check := func(path string, body object, status int) object {
			t.Helper()
			return ruleResponse(t, f.call(t, "POST", base+path, body, nil), status)
		}
		if out := check("/validate", object{"definition": graph}, 201); len(items(out["issues"])) > 0 {
			t.Fatal(out)
		}
		check("/publish", object{"expectedRevision": 2}, 201)
		f.count(t, "execution_graph_triggers where id=? and version=2", 1, id)
		out := f.post(t, "/"+id+"/invoke", object{"eventId": "fresh"}, 202)
		if out["status"] != "QUEUED" || out["version"] != float64(2) {
			t.Fatal(out)
		}
		f.count(t, "execution_flow_runs where version=2", 1)
	})
}
