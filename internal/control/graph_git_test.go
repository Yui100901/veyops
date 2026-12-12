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
	flow := object{"id": "start", "name": "checkout", "model": "FLOW_V2", "nodes": []any{
		object{"id": "start", "type": "START", "name": "start", "start": cfg},
		object{"id": "clone", "type": "CHECKOUT", "name": "clone", "checkout": object{"fullClone": false}},
		object{"id": "verify", "type": "CHECK", "name": "verify", "shell": object{"command": `test "$(cat App/version)" = first && test "$(git -C Tools rev-parse HEAD)" = ` + first + ` && test "$(git -C App rev-parse --is-shallow-repository)" = true`}},
		object{"id": "end", "type": "END", "name": "end", "finish": object{"workspaceRetention": "ALWAYS_KEEP"}},
	}, "edges": []any{object{"from": "start", "to": "clone"}, object{"from": "clone", "to": "verify"}, object{"from": "verify", "to": "end"}}}
	def := object{"canvas": selectFields(flow, "model", "nodes", "edges"), "flows": []any{flow}}
	put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,1,1,?,0,'u')", uuid.NewString(), project, encode(def))
	call := func(action string, body object, status int) object {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), "POST", prefix+"projects/"+project+"/execution-graph/flows/start/"+action, strings.NewReader(encode(body)))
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
	preview := call("preview", object{"version": 1}, 201)
	rows := items(preview["checkouts"])
	if len(rows) != 2 || at(rows[0], "commitSha") != first || at(rows[0], "path") != "App" || at(rows[1], "commitSha") != first || at(rows[1], "tag") != "v1" {
		t.Fatalf("unexpected checkout preview %v", preview)
	}
	body := object{"version": 1, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": "git-run"}
	id := field(call("run", body, 201), "id")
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
	head, err := os.ReadFile(filepath.Join(dir, ".veyops", "workspace", "graph-git", id, "App", ".git", "HEAD"))
	if err != nil || strings.TrimSpace(string(head)) != first || first == advanced {
		t.Fatalf("detached commit %q %v", head, err)
	}
	var raw string
	if err := q.row("select output_json from execution_node_runs where run_id=? and node_id='clone'", id).Scan(&raw); err != nil || !strings.Contains(raw, first) {
		t.Fatal("missing checkout receipt", err)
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
