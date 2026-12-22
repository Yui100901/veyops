package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestGraphTargetBatches(t *testing.T) { controlDatabases(t, testGraphTargetBatches) }

func testGraphTargetBatches(t *testing.T, driver, location string) {
	db, err := store.Open(t.Context(), driver, location, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	api := New(db, false)
	api.GraphRunner = api.graphRunner()
	router := chi.NewRouter()
	api.Register(router, map[string]bool{"execution-graphs": true}, "test")
	q := &request{api: api, Request: httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)}
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(table string, n int) {
		t.Helper()
		var actual int
		if err := q.row("select count(*) from " + table).Scan(&actual); err != nil || actual != n {
			t.Fatalf("%s got %d, want %d (%v)", table, actual, n, err)
		}
	}
	project, credential := uuid.NewString(), uuid.NewString()
	token := strings.Repeat("c", 64)
	ids := []string{"1bcedfa4-1154-4471-98d8-bc3bd187faed", "2bcedfa4-1154-4471-98d8-bc3bd187faed", "3bcedfa4-1154-4471-98d8-bc3bd187faed"}
	put("insert into users(id,username,password_hash,role,created_at,updated_at) values('u','operator','x','OPERATOR',0,0)")
	put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,0)", tokenHash(token), now()+600000)
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'p','batch-flow','u',0,0)", project)
	put("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'ssh','SSH_PASSWORD','x','private-nonce','x','u',0,0)", credential)
	for i, id := range ids {
		host := []string{"a", "b", "c"}[i]
		put("insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,?,?,'deploy',?,?,0,0)", id, host, host, credential, strings.Repeat("f", 64))
	}
	put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,'{}',0,0)", project, project)
	execution := object{"serverIds": []string{ids[2], ids[1], ids[0]}}
	flow := object{"id": "run", "name": "rollout", "model": "FLOW_V2", "nodes": []any{
		object{"id": "run", "name": "rollout", "type": "START", "start": object{"execution": execution}},
		object{"id": "script", "name": "script", "type": "SHELL", "shell": object{"command": "echo done"}},
		object{"id": "end", "type": "END", "name": "end", "finish": object{"workspaceRetention": "ALWAYS_KEEP"}},
	}, "edges": []any{object{"from": "run", "to": "script"}, object{"from": "script", "to": "end"}}}
	for version := 1; version <= 2; version++ {
		if version == 2 {
			delete(execution, "serverIds")
		}
		def := object{"canvas": selectFields(flow, "model", "nodes", "edges"), "flows": []any{flow}}
		put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,?,?,?,0,'u')", uuid.NewString(), project, version, version, encode(def))
	}
	base := prefix + "projects/" + project + "/execution-graph/"
	call := func(path string, body object) *httptest.ResponseRecorder {
		method := "POST"
		if body == nil {
			method = "GET"
		}
		req := httptest.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(encode(body)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	check := func(w *httptest.ResponseRecorder, status int) object {
		t.Helper()
		if w.Code != status {
			t.Fatalf("HTTP %d, want %d: %s", w.Code, status, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "private-nonce") || strings.Contains(w.Body.String(), credential) {
			t.Fatal("credential in batch response")
		}
		var reply object
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if status >= 400 {
			return reply
		}
		return obj(reply["data"])
	}
	concurrent := func(path string, body object) object {
		t.Helper()
		var replies [3]*httptest.ResponseRecorder
		var wg sync.WaitGroup
		for i := range replies {
			wg.Go(func() { replies[i] = call(path, body) })
		}
		wg.Wait()
		out := check(replies[0], 201)
		for _, w := range replies[1:] {
			if encode(check(w, 201)) != encode(out) {
				t.Fatal("retry returned different IDs")
			}
		}
		return out
	}
	const preview = "flows/run/preview-targets"
	const submit = "flows/run/run-targets"
	args := object{"version": 1}
	check(call(preview, object{"version": 1, "inputs": object{"serverIds": ids[:1]}}), 400)
	check(call("flows/run/preview", args), 400)
	check(call(preview, object{"version": 2, "inputs": object{"serverIds": []string{ids[1], ids[1]}}}), 400)
	check(call(preview, object{"version": 2, "inputs": object{"serverIds": ids[1:]}}), 201)
	put("update servers set is_active=0 where id=?", ids[1])
	invalid := check(call(preview, args), 400)
	if !strings.Contains(encode(invalid), "targetFailures") || !strings.Contains(encode(invalid), ids[1]) {
		t.Fatal(invalid)
	}
	put("update servers set is_active=1 where id=?", ids[1])
	data := check(call(preview, args), 201)
	const split = "flows/run/_preview-targets"
	ticket := check(call(split, args), 201)
	if encode(ticket["serverIds"]) != encode(ids) {
		t.Fatal(ticket)
	}
	member := split + "/" + field(ticket, "batchId") + "/"
	check(call(member+uuid.NewString(), object{}), 409)
	for i, id := range ids {
		got := check(call(member+id, object{}), 201)
		if got["configurationHash"] != at(items(data["targets"])[i], "preview", "configurationHash") {
			t.Fatal("split preview differs from batch")
		}
		check(call(member+id, object{}), 409)
	}
	stream := call(preview+"/stream", args)
	lines := strings.Split(strings.TrimSpace(stream.Body.String()), "\n")
	if stream.Code != 200 || len(lines) != 5 || !strings.Contains(lines[4], field(data, "configurationHash")) || !strings.Contains(lines[4], `"type":"result"`) || strings.Contains(stream.Body.String(), "private-nonce") {
		t.Fatalf("stream returned %d, %d lines", stream.Code, len(lines))
	}
	hashes := object{}
	for i, m := range items(data["targets"]) {
		if at(m, "serverId") != ids[i] {
			t.Fatal("non-deterministic target order")
		}
		hashes[ids[i]] = at(m, "preview", "configurationHash")
	}
	request := object{"version": 1, "expectedConfigurationHash": data["configurationHash"], "idempotencyKey": "confirm-once", "expectedTargetHashes": hashes}
	put("update servers set host='other' where id=?", ids[1])
	stale := check(call(submit, request), 409)
	if !strings.Contains(encode(stale), ids[1]) || strings.Contains(encode(stale), ids[0]) {
		t.Fatal("wrong drift attribution", stale)
	}
	put("update servers set host='b' where id=?", ids[1])
	put("alter table audit_logs rename to unavailable_audit")
	check(call(submit, request), 500)
	put("alter table unavailable_audit rename to audit_logs")
	count("release_batches", 0)
	count("execution_flow_runs", 0)
	count("tasks", 0)
	result := concurrent(submit, request)
	batch := field(result, "batchId")
	runs := items(result["runs"])
	if len(runs) != 3 || at(runs[0], "runId") != batch || batch == "" {
		t.Fatal(result)
	}
	count("execution_flow_runs", 3)
	count("release_batch_members", 3)
	request["inputs"] = object{"value": "changed"}
	check(call(submit, request), 409)
	delete(request, "inputs")
	status := func(id string) string {
		t.Helper()
		var state string
		if err := q.row("select status from execution_flow_runs where id=?", id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	t.Setenv("DATA_DIR", t.TempDir())
	queue := taskworker.NewQueue(db)
	queue.GraphCommands = true
	counts := map[string]int{}
	var mu sync.Mutex
	worker := taskworker.NewHost(queue, func(ctx context.Context, target taskworker.Target, cmd string, emit func([]byte) error, guard func(context.Context) error) taskworker.Result {
		if err := guard(ctx); err != nil {
			t.Error(err)
			return taskworker.Result{Status: "NEEDS_ATTENTION"}
		}
		mu.Lock()
		counts[target.ID]++
		fail := target.ID == ids[1] && counts[target.ID] == 1
		mu.Unlock()
		if fail {
			if err := emit([]byte("failed on server b")); err != nil {
				t.Error(err)
			}
			return taskworker.Result{Status: "FAILED"}
		}
		return taskworker.Result{Status: "SUCCESS"}
	}, taskLogDir(), 3)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	wait := func(id, want string) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) && !terminalTask(status(id)) {
			if err := api.GraphRunner.Advance(ctx, id); err != nil {
				t.Fatal(err)
			}
			worker.Wake()
			time.Sleep(15 * time.Millisecond)
		}
		if got := status(id); got != want {
			t.Fatalf("run %s got %s, want %s", id, got, want)
		}
	}
	for i, r := range runs {
		wait(field(obj(r), "runId"), []string{"SUCCESS", "FAILED", "SUCCESS"}[i])
	}
	batchPath := "batches/" + batch
	detail := check(call(batchPath, nil), 200)
	if len(items(detail["members"])) != 3 {
		t.Fatal(detail)
	}
	endpoint := func(i int) string { return batchPath + "/members/" + field(obj(runs[i]), "runId") + "/" }
	check(call(endpoint(0)+"preview-retry", object{}), 409)
	retry := endpoint(1)
	previewRetry := check(call(retry+"preview-retry", object{}), 201)
	if previewRetry["serverId"] != ids[1] {
		t.Fatal(previewRetry)
	}
	retryArgs := object{"expectedConfigurationHash": previewRetry["configurationHash"]}
	// The old member and its retry preview predate the current policy.
	put(`update execution_graph_versions set definition_json=replace(definition_json,'"execution":','"allowedSources":["CRON"],"execution":') where version=2`)
	put("update execution_graphs set published_version=2 where id=?", project)
	check(call(retry+"preview-retry", object{}), 403)
	check(call(retry+"retry", retryArgs), 403)
	check(call(preview, args), 403)
	count("execution_flow_runs", 3)
	put("update execution_graphs set published_version=1 where id=?", project)
	put("update users set role='VIEWER' where id='u'")
	check(call(retry+"retry", retryArgs), 403)
	put("update users set role='OPERATOR' where id='u'")
	put("update execution_flow_runs set status='NEEDS_ATTENTION' where id=?", at(runs[1], "runId"))
	check(call(retry+"retry", retryArgs), 409)
	put("update execution_flow_runs set status='FAILED' where id=?", at(runs[1], "runId"))
	put("update servers set host='changed' where id=?", ids[1])
	check(call(retry+"retry", retryArgs), 409)
	count("execution_flow_runs", 3)
	put("update servers set host='b' where id=?", ids[1])
	put("update servers set is_active=0 where id=?", ids[0])
	repeated := concurrent(retry+"retry", retryArgs)
	wait(field(repeated, "runId"), "SUCCESS")
	check(call(retry+"preview-retry", object{}), 409)
	check(call(retry+"retry", object{"expectedConfigurationHash": strings.Repeat("0", 64)}), 409)
	if encode(check(call(submit, request), 201)) != encode(result) {
		t.Fatal("original receipt changed")
	}
	members := items(check(call(batchPath, nil), 200)["members"])
	if len(members) != 4 || at(members[2], "previousId") != at(runs[1], "runId") || at(members[2], "attempt") != float64(2) || at(members[2], "serverId") != ids[1] {
		t.Fatal(members)
	}
	count("execution_flow_runs", 4)
	count("tasks", 4)
	var failedTask, failedTarget string
	if err := q.row("select n.task_id,x.id from execution_node_runs n join task_targets x on x.task_id=n.task_id where n.run_id=? and n.node_id='script'", at(runs[1], "runId")).Scan(&failedTask, &failedTarget); err != nil {
		t.Fatal(err)
	}
	log, state, err := taskLogFor(q, failedTask, failedTarget, 0)
	if err != nil || state != "FAILED" || !strings.Contains(log.Content, "failed on server b") {
		t.Fatalf("original target log after retry: %q %q %v", state, log.Content, err)
	}
	count("audit_logs where action='execution-flow.batch.retry'", 1)
	mu.Lock()
	defer mu.Unlock()
	if counts[ids[0]] != 1 || counts[ids[1]] != 2 || counts[ids[2]] != 1 {
		t.Fatal(counts)
	}
}
