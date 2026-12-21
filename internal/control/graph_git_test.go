package control

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestGraphGitCheckout(t *testing.T) { controlDatabases(t, testGraphGitCheckout) }

func testGraphGitCheckout(t *testing.T, driver, location string) {
	graphCheckoutScenario(t, driver, location, false)
}

func TestGraphServiceSourceReview(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) { graphCheckoutScenario(t, driver, location, true) })
}

func graphCheckoutScenario(t *testing.T, driver, location string, review bool) {
	url, first, advance := graphGitRemote(t)
	dir, password := t.TempDir(), uuid.NewString()
	port, fingerprint := graphCheckoutHost(t, dir, password)
	db, err := store.Open(t.Context(), driver, location, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	api := New(db, false)
	api.Vault, err = secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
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
	project, server := uuid.NewString(), uuid.NewString()
	token := strings.Repeat("a", 64)
	put("insert into users(id,username,password_hash,role,created_at,updated_at) values('u','operator','x','OPERATOR',0,0)")
	put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,0)", tokenHash(token), now()+600000)
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'p','graph-git','u',0,0)", project)
	var private []string
	credential := func(kind, user, pass string) string {
		id := uuid.NewString()
		env, err := api.Vault.Seal(map[string]string{"username": user, "password": pass})
		if err != nil {
			t.Fatal(err)
		}
		put("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,?,?,?,?,?,'u',0,0)", id, id, kind, env.Ciphertext, env.Nonce, env.Tag)
		private = append(private, env.Nonce, pass, id)
		return id
	}
	put("insert into servers(id,name,host,port,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'git-host','127.0.0.1',?,'deploy',?,?,0,0)", server, port, credential("SSH_PASSWORD", "deploy", password), fingerprint)
	repo1, repo2 := uuid.NewString(), uuid.NewString()
	gitCredential := credential("GIT_TOKEN", "git", "fixture-git-first")
	put("insert into repositories(id,project_id,name,clone_url,credential_id,created_at,updated_at) values(?,?, 'app',?,?,0,0),(?,?,'tools',?,?,0,0)", repo1, project, url+"/App.git", gitCredential, repo2, project, url+"/Tools.git", credential("GIT_PASSWORD", "git", "fixture-git-second"))
	put("insert into execution_graphs(id,project_id,revision,published_version,draft_json,created_at,updated_at) values(?,?,1,1,'{}',0,0)", project, project)
	cfg := object{"execution": object{"serverId": server}, "sources": []any{object{"id": "a", "repositoryId": repo1}, object{"id": "t", "repositoryId": repo2, "ref": object{"kind": "TAG", "value": "v1"}}}}
	cfg["parameters"] = []any{object{"key": "FAST_BUILD", "kind": "BOOLEAN", "defaultValue": false}}
	flow := object{"id": "start", "name": "checkout", "model": "FLOW_V2", "nodes": []any{
		object{"id": "start", "type": "START", "name": "start", "start": cfg},
		object{"id": "clone", "type": "CHECKOUT", "name": "clone", "checkout": object{"fullClone": false}},
		object{"id": "verify", "type": "CHECK", "name": "verify", "shell": object{"command": `test "$VEYOPS_FLOW_RUN_ID" = "$VEYOPS_RUN_ID" && test "$VEYOPS_RUN_NUMBER" -gt 0 && test "$VEYOPS_RUN_URL" = "#/projects/$VEYOPS_PROJECT_ID/execution-graph?run=$VEYOPS_RUN_ID" && test "$VEYOPS_FLOW_ID:$VEYOPS_FLOW_NAME:$VEYOPS_GRAPH_VERSION:$VEYOPS_TRIGGER_TYPE:$FAST_BUILD" = "start:checkout:1:MANUAL:false" && test "$VEYOPS_GIT_1_COMMIT_SHA" = "$(git -C App rev-parse HEAD)" && test "$VEYOPS_GIT_2_COMMIT_SHA" = "$(git -C Tools rev-parse HEAD)" && test "$VEYOPS_GIT_2_REF" = refs/tags/v1 && test "$VEYOPS_GIT_REF" = "refs/heads/$VEYOPS_GIT_BRANCH" && test "$(cat App/version)" = first && test "$(git -C App rev-parse HEAD)" = ` + first + ` && test "$(git -C Tools rev-parse HEAD)" = ` + first + ` && test "$(git -C App rev-parse --is-shallow-repository)" = true`}},
		object{"id": "end", "type": "END", "name": "end", "finish": object{"workspaceRetention": "ALWAYS_KEEP"}},
	}, "edges": []any{object{"from": "start", "to": "clone"}, object{"from": "clone", "to": "verify"}, object{"from": "verify", "to": "end"}}}
	service, definition := uuid.NewString(), uuid.NewString()
	if review {
		put("insert into services(id,project_id,name,slug,service_type,created_at,updated_at) values(?,?,'Site','site','CUSTOM',0,0)", service, project)
		put("insert into project_artifact_definitions(id,project_id,name,slug,kind,relative_path,description,created_at,updated_at) values(?,?,'app','app','FILE','App/version','',0,1)", definition, project)
		cfg["release"] = object{"serviceId": service}
		addGraphEnvironmentFile(cfg, flow)
		private = append(private, "fixture-git-env-private")
		nodes, edges := items(flow["nodes"]), items(flow["edges"])
		obj(obj(nodes[2])["shell"])["command"] = `test "$VEYOPS_SERVICE_ID" = ` + service + ` && test "$VEYOPS_SERVICE_SLUG" = site && test "$VEYOPS_SERVICE_RUNTIME_NAME" = graph-git.site && ` + field(obj(obj(nodes[2])["shell"]), "command")
		obj(obj(nodes[3])["finish"])["artifacts"] = []any{object{"artifactDefinitionId": definition}}
		flow["nodes"] = []any{nodes[0], object{"id": "review", "type": "SOURCE_REVIEW", "name": "review"}, nodes[1], nodes[2], nodes[3]}
		flow["edges"] = []any{object{"from": "start", "to": "review"}, object{"from": "review", "to": "clone"}, edges[1], edges[2]}
	}
	def := object{"canvas": selectFields(flow, "model", "nodes", "edges"), "flows": []any{flow}}
	put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,1,1,?,0,'u')", uuid.NewString(), project, encode(def))
	call := func(action string, body object, status int) object {
		t.Helper()
		route := "flows/start/" + action
		if strings.HasPrefix(action, "runs/") || strings.HasPrefix(action, "batches/") {
			route = action
		}
		req := httptest.NewRequestWithContext(t.Context(), "POST", prefix+"projects/"+project+"/execution-graph/"+route, strings.NewReader(encode(body)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s HTTP %d want %d %s", action, w.Code, status, w.Body.String())
		}
		for _, hide := range append(private, url) {
			if strings.Contains(w.Body.String(), hide) {
				t.Fatal("private credential or address in graph response")
			}
		}
		var reply object
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		return obj(reply["data"])
	}
	if review {
		put("update services set archived_at=1 where id=?", service)
		call("preview", object{"version": 1}, 409)
		put("update services set archived_at=null where id=?", service)
		if got := call("run-defaults", object{"version": 1, "idempotencyKey": "review-defaults"}, 201); got["outcome"] != "NEEDS_CONFIRMATION" || got["nodeId"] != "review" {
			t.Fatal("defaults skipped review", got)
		}
	}
	preview := call("preview", object{"version": 1}, 201)
	rows := items(preview["checkouts"])
	if len(rows) != 2 || at(rows[0], "commitSha") != first || at(rows[0], "path") != "App" || at(rows[1], "commitSha") != first || at(rows[1], "tag") != "v1" {
		t.Fatalf("unexpected checkout preview %v", preview)
	}
	body := object{"version": 1, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": "git-run"}
	if review {
		entries := items(at(preview, "simplified", "environmentEntries"))
		if len(entries) != 3 || at(entries[1], "commitSha") != first || at(entries[1], "path") != ".env" || at(entries[1], "repositoryId") != repo1 || at(entries[1], "keys") != nil {
			t.Fatal("invalid file preview")
		}
		gates := items(preview["gates"])
		if len(gates) != 1 || at(gates[0], "kind") != "SOURCE_REVIEW" || at(preview, "simplified", "serviceId") != service {
			t.Fatal("missing source gate or service", preview)
		}
		put("update services set runtime_name='different' where id=?", service)
		call("run", body, 409)
		put("update services set runtime_name=null where id=?", service)
	}
	submitted := call("run", body, 201)
	id := field(submitted, "id")
	advanced := advance()
	if replay := field(call("run", body, 201), "id"); replay != id {
		t.Fatal("replayed Git run changed identity")
	}
	body["idempotencyKey"] = "changed"
	call("run", body, 409)
	batch := call("preview-targets", object{"version": 1}, 201)
	targets := items(batch["targets"])
	if len(targets) != 1 || at(items(at(targets[0], "preview", "checkouts"))[0], "commitSha") != advanced {
		t.Fatal("batch failed to resolve latest branch")
	}
	if review {
		node := findObject(items(submitted["nodes"]), "nodeId", "review")
		out := obj(node["output"])
		scope := obj(out["scope"])
		hash := field(out, "scopeHash")
		sources := items(scope["sources"])
		if node["status"] != "WAITING" || scope["kind"] != "SOURCE_REVIEW" || len(sources) != 2 || at(sources[0], "commitSha") != first || at(sources[1], "commitSha") != first || hash != graphRunDigest([]any{id, "review", preview["configurationHash"], scope}) {
			t.Fatal("invalid review scope", node)
		}
		path := "runs/" + id + "/nodes/review/decision"
		decision := object{"decision": "APPROVE", "expectedScopeHash": hash}
		call(path, decision, 403)
		put("update users set role='ADMIN' where id='u'")
		call(path, object{"decision": "APPROVE"}, 409)
		call(path, object{"decision": "APPROVE", "expectedScopeHash": strings.Repeat("0", 64)}, 409)
		if rows, err := q.rows("select id from tasks"); err != nil || len(rows) != 0 {
			t.Fatal("work dispatched before review", err)
		}
		got := call(path, decision, 201)
		if at(findObject(items(got["nodes"]), "nodeId", "review"), "output", "review", "hash") != hash {
			t.Fatal("missing review proof", got)
		}
		call(path, decision, 409)
		if rows, err := q.rows("select id from audit_logs where resource_id=? and action='execution-flow.source-review.decision'", id); err != nil || len(rows) != 1 {
			t.Fatal("missing unique review audit", err)
		}
	}
	queue := taskworker.NewQueue(db)
	queue.GraphCommands = true
	logs := t.TempDir()
	worker := taskworker.NewHost(queue, taskworker.SSH(queue, api.Vault), logs, 2)
	worker.ConfigureFiles(api.Vault)
	api.GraphRunner.Guard, api.GraphRunner.Wake = queue.CheckOwner, worker.Wake
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	await := func(id, status string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if worker.State().Ready {
				if err := api.GraphRunner.Advance(ctx, id); err != nil {
					t.Fatal(err)
				}
				var actual string
				if err := q.row("select status from execution_flow_runs where id=?", id).Scan(&actual); err != nil {
					t.Fatal(err)
				}
				if terminalTask(actual) {
					if actual != status {
						rows, _ := q.rows("select name,status,error_summary from tasks order by created_at")
						t.Fatalf("got %s want %s %+v", actual, status, rows)
					}
					return
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("timeout waiting for Git worker")
	}
	await(id, "SUCCESS")
	if !review {
		// The branch has advanced, so the batch's CHECK now fails. A
		// same-commit retry is allowed, but advancing again must prevent both
		// preview and submission even with a previously valid preview hash.
		receipt := call("run-targets", object{"version": 1, "expectedConfigurationHash": batch["configurationHash"], "idempotencyKey": "retry-git"}, 201)
		member := field(obj(items(receipt["runs"])[0]), "runId")
		await(member, "FAILED")
		path := "batches/" + field(receipt, "batchId") + "/members/"
		hash := call(path+member+"/preview-retry", object{}, 201)["configurationHash"]
		retry := call(path+member+"/retry", object{"expectedConfigurationHash": hash}, 201)
		next := field(retry, "runId")
		await(next, "FAILED")
		hash = call(path+next+"/preview-retry", object{}, 201)["configurationHash"]
		advance()
		call(path+next+"/preview-retry", object{}, 409)
		call(path+next+"/retry", object{"expectedConfigurationHash": hash}, 409)
	}
	if review {
		var artifactService string
		if err := q.row("select service_id from artifacts where graph_run_id=? and artifact_definition_id=?", id, definition).Scan(&artifactService); err != nil || artifactService != service {
			t.Fatal("lost artifact service", err)
		}
		if rows, err := q.rows("select id from tasks where service_id=?", service); err != nil || len(rows) != 3 {
			t.Fatal("missing service in linked tasks", err)
		}
	}
	head, err := os.ReadFile(filepath.Join(dir, ".veyops", "workspace", "graph-git", id, "App", ".git", "HEAD"))
	if err != nil || strings.TrimSpace(string(head)) != first || first == advanced {
		t.Fatalf("detached commit %q %v", head, err)
	}
	var raw string
	if review {
		if err := q.row("select inputs_json from execution_flow_runs where id=?", id).Scan(&raw); err != nil || strings.Contains(raw, "fixture-git-env-private") || strings.Contains(raw, "from-file") || !strings.Contains(raw, "fileBindings") {
			t.Fatal("unexpected environment snapshot", err)
		}
	}
	if err := q.row("select output_json from execution_node_runs where run_id=? and node_id='clone'", id).Scan(&raw); err != nil || !strings.Contains(raw, first) {
		t.Fatal("missing checkout receipt", err)
	}
	if !review {
		f := &ruleFixture{q: q, router: router, token: token, server: server, project: project, base: "projects/" + project + "/execution-graph/triggers"}
		testBuildGrants(t, f, repo1, dir, await)
	}
	payloads, err := q.rows("select payload_json from tasks")
	if err != nil || strings.Contains(encode(payloads), "fixture-git-") {
		t.Fatal("credential in task", err)
	}
	if err := filepath.Walk(logs, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if bytes.Contains(b, []byte("fixture-git-")) {
			t.Error("credential in log")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
