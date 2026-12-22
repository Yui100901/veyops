package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
)

func TestGraphRunStart(t *testing.T) {
	controlDatabases(t, testGraphRunStart)
}

func testGraphRunStart(t *testing.T, driver, location string) {
	db, err := store.Open(t.Context(), driver, location, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	api := New(db, false)
	router := chi.NewRouter()
	api.Register(router, map[string]bool{"execution-graphs": true}, "fixture")
	q := &request{api: api, Request: httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)}
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Fixed identifiers, nonce and expected digests from the Nest FLOW_V2
	// runner. A preview or a retry may straddle a change of execution owner.
	const (
		project     = "dc654435-410e-48ee-be24-de4a04cfd9e8"
		server      = "1bcedfa4-1154-4471-98d8-bc3bd187faed"
		credential  = "78c082fd-7a12-49e4-8208-cf5788ddeaa5"
		nonce       = "SohA8XJQq2zw9DkC"
		configHash  = "4e67c523e0f6d072996e6cc4799f4b227051c30a0ef3aeb1c64a47f3697716c7"
		requestHash = "e22bb3a5fea3ae8764521c1e4d9d40813e2f6c04e7d8428fea706718415feba9"
	)
	token := strings.Repeat("b", 64)
	call := func(path string, body object) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), "POST", prefix+"projects/"+project+"/execution-graph/flows/start/"+path, strings.NewReader(encode(body)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	check := func(path string, w *httptest.ResponseRecorder, status int) object {
		t.Helper()
		if w.Code != status {
			t.Fatalf("%s: HTTP %d, want %d, body %s", path, w.Code, status, w.Body.String())
		}
		if strings.Contains(w.Body.String(), nonce) || strings.Contains(w.Body.String(), credential) {
			t.Fatal("leaked the target's credentials")
		}
		var res struct{ Data object }
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return res.Data
	}
	post := func(path string, body object, status int) object {
		t.Helper()
		return check(path, call(path, body), status)
	}
	inputs := object{"value": "manual"}
	preview := object{"version": 1, "inputs": inputs}
	post("preview", preview, 401)
	put("insert into users(id,username,password_hash,role,created_at,updated_at) values('u','operator','x','VIEWER',0,0)")
	put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,0)", tokenHash(token), now()+600000)
	post("run", object{}, 403)
	put("update users set role='OPERATOR' where id='u'")
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'p','typed-flow','u',0,0)", project)
	put("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'ssh','SSH_PASSWORD','x',?,'x','u',0,0)", credential, nonce)
	put("insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'Execution server 127.0.0.1','127.0.0.1','fixture',?,?,0,0)", server, credential, strings.Repeat("a", 64))
	put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,'{}',0,0)", project, project)
	publish := func(version int, flow object) {
		t.Helper()
		canvas := selectFields(flow, "model", "nodes", "edges")
		canvas["endpoints"] = []any{object{"startId": "start", "endId": "end"}}
		def := object{"canvas": canvas, "flows": []any{flow}}
		put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,?,?,?,0,'u')", encode(version), project, version, version, encode(def))
		put("update execution_graphs set revision=?,published_version=? where id=?", version, version, project)
	}
	flow, err := parseObject(`{"id":"start","name":"Choose a route","model":"FLOW_V2","nodes":[
		{"id":"start","name":"Choose a route","type":"START","start":{"execution":{"serverId":"` + server + `"},"environmentEntries":[{"kind":"VARIABLE","key":"REF","value":"manual"}]}},
		{"id":"check","name":"Check release ref","type":"CONDITION","condition":{"value":"refs/heads/release"}},
		{"id":"wait","name":"Wait before release","type":"DELAY","delaySeconds":60},
		{"id":"skip","name":"Skip wait","type":"LOG","message":"no\u0000release"},
		{"id":"end","name":"Continue","type":"END"}
	],"edges":[{"from":"start","to":"check"},{"from":"check","to":"wait","when":"TRUE"},{"from":"check","to":"skip","when":"FALSE"},{"from":"wait","to":"end"},{"from":"skip","to":"end"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	publish(1, flow)
	post("preview", object{"version": 1, "inputs": object{"parameters": object{"bad": "value"}}}, 400)
	post("preview", object{"version": 1, "inputs": object{"serverIds": []string{credential}}}, 400)
	// Preview can display pending branches, but submitting without a
	// decision value must not enqueue an immediately failing run.
	noInput := post("preview", object{"version": 1}, 201)
	if result := post("run-defaults", object{"version": 1, "idempotencyKey": "missing"}, 201); result["outcome"] != "NEEDS_CONFIRMATION" || result["nodeId"] != "check" {
		t.Fatalf("unexpected missing input result %v", result)
	}
	post("run", object{"version": 1, "idempotencyKey": "missing", "expectedConfigurationHash": noInput["configurationHash"]}, 400)
	plan := post("preview", preview, 201)
	if plan["configurationHash"] != configHash || at(plan, "planSections", "开始配置与交付") != configHash || at(items(plan["routing"])[1], "status") != "EXCLUDED" || at(items(plan["routing"])[2], "status") != "CERTAIN" {
		t.Fatalf("unexpected preview %s", encode(plan))
	}
	body := object{"version": 1, "idempotencyKey": "test-key", "expectedConfigurationHash": configHash, "inputs": inputs, "expectedPlanSections": plan["planSections"]}
	api.GraphRunner = api.graphRunner()
	api.GraphRunner.Guard = func(context.Context, *sql.Tx) error { return reject(503, "lost lease") }
	post("run", body, 503)
	api.GraphRunner.Guard = nil
	put("update credentials set nonce='rotated' where id=?", credential)
	post("run", body, 409)
	put("update credentials set nonce=? where id=?", nonce, credential)
	// Racing copies of one submission must receive the same persisted run.
	other := make(chan *httptest.ResponseRecorder, 1)
	go func() { other <- call("run", body) }()
	first, second := call("run", body), <-other
	res := check("run", first, 201)
	if duplicate := check("run", second, 201); duplicate["id"] != res["id"] {
		t.Fatalf("duplicate run %v", duplicate)
	}
	if res["status"] != "SUCCESS" || at(findObject(items(res["nodes"]), "nodeId", "wait"), "status") != "SKIPPED" {
		t.Fatalf("unexpected run %s", encode(res))
	}
	var log string
	if err := q.row("select log from execution_node_runs where run_id=? and node_id='skip'", res["id"]).Scan(&log); err != nil || log != "no\uFFFDrelease" {
		t.Fatalf("unexpected persisted log: %q, err=%v", log, err)
	}
	var hash, snapshot string
	if err := q.row("select request_hash,inputs_json from execution_flow_runs where id=?", res["id"]).Scan(&hash, &snapshot); err != nil || hash != requestHash || !strings.Contains(snapshot, nonce) {
		t.Fatalf("frozen run: err=%v, digest=%s, snapshot=%s", err, hash, snapshot)
	}
	put("update servers set is_active=0 where id=?", server)
	if retry := post("run", body, 201); retry["id"] != res["id"] {
		t.Fatalf("retry created new run: %v", retry)
	}
	post("preview", preview, 400)
	inputs["value"] = "refs/heads/release"
	post("run", body, 409)
	body["idempotencyKey"] = "release"
	post("run", body, 409)
	put("update servers set is_active=1 where id=?", server)
	plan = post("preview", preview, 201)
	body["expectedConfigurationHash"], body["expectedPlanSections"] = plan["configurationHash"], plan["planSections"]
	if res = post("run", body, 201); res["status"] != "WAITING" || at(findObject(items(res["nodes"]), "nodeId", "skip"), "status") != "SKIPPED" {
		t.Fatalf("unexpected waiting run %s", encode(res))
	}
	var count int
	if err := q.row("select count(*) from execution_flow_runs").Scan(&count); err != nil || count != 2 {
		t.Fatalf("request deduplication: %v, %d runs", err, count)
	}

	// A remote step still requires the latest publication and a unique server.
	nodes := items(flow["nodes"])
	flow["nodes"] = []any{nodes[0], object{"id": "skip", "name": "Check target", "type": "CHECK", "shell": object{"command": "true"}}, nodes[4]}
	flow["edges"] = []any{object{"from": "start", "to": "skip"}, object{"from": "skip", "to": "end"}}
	start := obj(at(nodes[0], "start"))
	delete(start, "execution")
	publish(2, flow)
	defaults := object{"version": 1, "idempotencyKey": "default"}
	post("run-defaults", defaults, 409)
	defaults["version"] = 2
	if result := post("run-defaults", defaults, 201); result["outcome"] != "NEEDS_CONFIRMATION" || result["nodeId"] != "start" {
		t.Fatalf("unexpected confirmation %v", result)
	}
	post("preview", object{"version": 2}, 400)
	post("preview", object{"version": 2, "inputs": object{"serverIds": []string{server}}}, 201)
	flow["nodes"] = []any{nodes[0], nodes[3], nodes[4]}
	// The frozen format distinguishes omitted entries from empty arrays.
	start["execution"] = object{"serverIds": []string{server}}
	start["environmentEntries"], start["artifacts"] = []any{}, []any{}
	obj(nodes[4])["finish"] = object{"artifacts": []any{}}
	put("insert into project_variables(id,project_id,key,value_text,is_secret) values('p',?,'REF','default',0)", project)
	publish(3, flow)
	defaults["version"] = 3
	result := post("run-defaults", defaults, 201)
	if result["outcome"] != "STARTED" || field(result, "runId") == "" {
		t.Fatalf("unexpected defaults result %v", result)
	}
	var config string
	if err := q.row("select request_hash, configuration_hash from execution_flow_runs where id=?", result["runId"]).Scan(&hash, &config); err != nil ||
		hash != "4ed6d37a141230ea9945616938ad2602d8878028d3c81f74dd257b7d3ab188e3" || config != "5a8fee3d6cbdbab872c4885d1aa4ac8c8bfe33fcdb6142fd34627263dc288c01" {
		t.Fatalf("default run snapshot: %v, request=%s, config=%s", err, hash, config)
	}
	put("update project_variables set value_text='replacement' where id='p'")
	if next := post("preview", object{"version": 3}, 201); next["configurationHash"] == config || strings.Contains(encode(next), "replacement") {
		t.Fatalf("stale or exposed project variable: %v", next)
	}
	put("update execution_graph_versions set retired_at=1 where version=3")
	post("preview", object{"version": 3}, 409)
	if retry := post("run-defaults", defaults, 201); retry["runId"] != result["runId"] {
		t.Fatalf("new run on retry %v", retry)
	}
	// An unsupported action, even downstream from a control node, must
	// not acquire a queue slot or receive a synthetic successful preview.
	obj(nodes[3])["type"] = "SHELL"
	publish(4, flow)
	post("preview", object{"version": 4}, 503)
	post("run-defaults", object{"version": 4, "idempotencyKey": "shell"}, 503)
	delete(flow, "model")
	publish(5, flow)
	post("preview", object{"version": 5}, 409)
	post("run-defaults", object{"version": 5, "idempotencyKey": "legacy"}, 409)
	if err := q.row("select count(*) from execution_flow_runs").Scan(&count); err != nil || count != 3 {
		t.Fatalf("unexpected runs: %d (%v)", count, err)
	}
	if err := q.row("select count(*) from audit_logs where action='execution-flow.run'").Scan(&count); err != nil || count != 3 {
		t.Fatalf("unexpected run audits: %d (%v)", count, err)
	}
	checkGraphCommands(t, q, server, put, publish, post, func(id string) {
		req := httptest.NewRequestWithContext(t.Context(), "POST", prefix+"projects/"+project+"/execution-graph/runs/"+id+"/cancel", nil)
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		check("cancel", w, 201)
	})
}
