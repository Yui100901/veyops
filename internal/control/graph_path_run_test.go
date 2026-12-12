package control

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

// Exercise the real task transport and archive protocol against a disposable
// HOME. Only the SSH daemon is a fixture, on a loopback port with a pinned key.
func TestGraphPathRun(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires GNU tar, find, realpath and flock")
	}
	controlDatabases(t, testGraphPathRun)
}
func testGraphPathRun(t *testing.T, driver, location string) {
	home := t.TempDir()
	fixture := runtimeLogFixture{unitAction: func(ch ssh.Channel, cmd string) bool {
		run := exec.CommandContext(t.Context(), "bash", "-c", cmd)
		run.Dir = home
		run.Env = append(os.Environ(), "HOME="+home)
		var stderr bytes.Buffer
		run.Stdout, run.Stderr = ch, &stderr
		if cmd == "bash -s" {
			raw, err := io.ReadAll(io.LimitReader(ch, 512<<10))
			if err != nil {
				t.Error(err)
				return false
			}
			run.Stdin = bytes.NewReader(raw)
		}
		if err := run.Run(); err != nil && stderr.Len() > 0 {
			t.Log("shell", err, stderr.String())
		}
		code := uint32(run.ProcessState.ExitCode())
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
		return true
	}}
	q, _, server, token := setupRuntimeHTTP(t, driver, location, &fixture)
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	router := chi.NewRouter()
	q.api.Register(router, map[string]bool{"execution-graphs": true}, "fixture")
	queue := taskworker.NewQueue(q.api.Database)
	queue.GraphCommands = true
	worker := taskworker.NewHost(queue, taskworker.SSH(queue, q.api.Vault), t.TempDir(), 2)
	worker.ConfigureFiles(q.api.Vault)
	r := q.api.graphRunner()
	r.Guard = queue.CheckOwner
	r.Wake = worker.Wake
	q.api.GraphRunner = r
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for !worker.State().Ready && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !worker.State().Ready {
		t.Fatal("worker did not start")
	}
	project, dir, file, full := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	put("update users set role='OPERATOR' where id='user'")
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','user',0,0)", project)
	put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,'{}',0,0)", project, project)
	for _, d := range [][4]string{{dir, "site", "DIRECTORY", "out"}, {file, "note", "FILE", "out/readme"}, {full, "workspace", "DIRECTORY", "."}} {
		put("insert into project_artifact_definitions(id,project_id,name,slug,kind,relative_path,description,created_at,updated_at) values(?,?,?,?,?,?,'',0,1)", d[0], project, d[1], d[1], d[2], d[3])
	}
	publish := func(version int, inputs, outputs []any, command, retention string) {
		flow := object{"id": "start", "name": "paths", "model": "FLOW_V2", "nodes": []any{
			object{"id": "start", "type": "START", "name": "start", "start": object{"execution": object{"serverId": server}, "artifacts": inputs}},
			object{"id": "shell", "type": "SHELL", "name": "run", "shell": object{"command": command}},
			object{"id": "end", "type": "END", "name": "end", "finish": object{"workspaceRetention": retention, "artifacts": outputs}},
		}, "edges": []any{object{"from": "start", "to": "shell"}, object{"from": "shell", "to": "end"}}}
		if version == 3 || version == 4 {
			nodes := items(flow["nodes"])
			obj(nodes[1])["type"] = "BUILD"
			delete(obj(nodes[1]), "shell")
			obj(nodes[1])["build"] = object{"buildCommand": command}
			if version == 3 {
				flow["nodes"] = []any{nodes[0], object{"id": "checkout", "name": "checkout", "type": "CHECKOUT"}, nodes[1], nodes[2]}
				flow["edges"] = []any{object{"from": "start", "to": "checkout"}, object{"from": "checkout", "to": "shell"}, object{"from": "shell", "to": "end"}}
			}
		}
		def := object{"canvas": object{"model": "FLOW_V2"}, "flows": []any{flow}}
		put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,?,?,?,0,'user')", uuid.NewString(), project, version, version, encode(def))
		put("update execution_graphs set revision=?,published_version=? where id=?", version, version, project)
	}
	post := func(action string, body object, code int) object {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, "POST", prefix+"projects/"+project+"/execution-graph/flows/start/"+action, strings.NewReader(encode(body)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var res struct{ Data object }
		if w.Code != code || json.Unmarshal(w.Body.Bytes(), &res) != nil {
			t.Fatalf("%s status %d want %d: %s", action, w.Code, code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), home) || strings.Contains(w.Body.String(), "ownerToken") || strings.Contains(w.Body.String(), "sourceHostKeyFingerprint") {
			t.Fatal("leaked artifact capability")
		}
		return res.Data
	}
	settle := func(body object, want string) string {
		t.Helper()
		id := field(post("run", body, 201), "id")
		for time.Now().Before(deadline) {
			if err := r.Advance(ctx, id); err != nil {
				t.Fatal(err)
			}
			var status string
			if err := q.row("select status from execution_flow_runs where id=?", id).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if terminalTask(status) {
				if status != want {
					records, _ := q.rows("select name,status,error_summary from tasks order by created_at")
					steps, _ := q.rows("select step_key,status,result_json from task_steps order by started_at")
					t.Fatalf("run %s want %s, tasks %v steps %v", status, want, records, steps)
				}
				if field(post("run", body, 201), "id") != id {
					t.Fatal("duplicate run")
				}
				return id
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatal("worker did not settle")
		return ""
	}
	publish(1, []any{object{"artifactDefinitionId": dir, "source": "CURRENT", "key": "DIST"}}, []any{object{"artifactDefinitionId": dir}, object{"artifactDefinitionId": file}, object{"artifactDefinitionId": full}},
		`test "$VEYOPS_ARTIFACT_DIST" = "$VEYOPS_ARTIFACT_SITE" && mkdir -p "$VEYOPS_ARTIFACT_SITE" && printf release > out/readme && printf local > out/.env && ln -s out/readme link`, "KEEP_ON_FAILURE")
	preview := post("preview", object{"version": 1}, 201)
	body := object{"version": 1, "idempotencyKey": "build", "expectedConfigurationHash": preview["configurationHash"]}
	put("update project_artifact_definitions set updated_at=2 where id=?", dir)
	post("run", body, 409)
	body["expectedConfigurationHash"] = post("preview", object{"version": 1}, 201)["configurationHash"]
	run := settle(body, "SUCCESS")
	fetch := func(def string) (string, string) {
		t.Helper()
		var key, id string
		if err := q.row("select storage_key,id from artifacts where graph_run_id=? and artifact_definition_id=? and verification_status='AVAILABLE'", run, def).Scan(&key, &id); err != nil {
			t.Fatal(err)
		}
		return key, id
	}
	directory, dirID := fetch(dir)
	doc, fileID := fetch(file)
	whole, wholeID := fetch(full)
	check := func(name, want string) {
		t.Helper()
		v, err := os.ReadFile(name)
		if err != nil || string(v) != want {
			t.Fatalf("bad payload %s: %q %v", name, v, err)
		}
	}
	check(filepath.Join(directory, "readme"), "release")
	check(doc, "release")
	check(filepath.Join(whole, "link"), "release")
	check(filepath.Join(whole, "out", ".env"), "local")
	for _, name := range []string{filepath.Join(directory, ".env"), filepath.Join(home, ".veyops", "workspace", "demo", run)} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatal("expected absent", name, err)
		}
	}
	if entries, _ := filepath.Glob(filepath.Join(whole, ".veyops-owner-*")); len(entries) != 0 {
		t.Fatal("copied workspace token")
	}
	var count int
	if err := q.row("select count(*) from audit_logs where action='artifact.register'").Scan(&count); err != nil || count != 3 {
		t.Fatal(count, err)
	}
	publish(2, []any{object{"artifactDefinitionId": dir, "source": "RUN_PARAMETER", "key": "VERSION"}, object{"artifactDefinitionId": file, "source": "FIXED", "artifactId": fileID}}, []any{},
		`test "$(cat "$VEYOPS_ARTIFACT_VERSION/readme")" = release && test "$(cat "$VEYOPS_ARTIFACT_NOTE")" = release && printf delivered > proof`, "ALWAYS_KEEP")
	post("preview", object{"version": 2}, 400)
	if result := post("run-defaults", object{"version": 2, "idempotencyKey": "choose"}, 201); result["outcome"] != "NEEDS_CONFIRMATION" {
		t.Fatal("expected version picker", result)
	}
	parameters := object{"artifact:VERSION": fileID}
	inputs := object{"parameters": parameters}
	post("preview", object{"version": 2, "inputs": inputs}, 409)
	parameters["artifact:VERSION"] = dirID
	preview = post("preview", object{"version": 2, "inputs": inputs}, 201)
	body = object{"version": 2, "inputs": inputs, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": "consume"}
	delivered := settle(body, "SUCCESS")
	check(filepath.Join(home, ".veyops", "workspace", "demo", delivered, "proof"), "delivered")
	if err := os.WriteFile(doc, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	body["idempotencyKey"] = "tamper"
	changed := settle(body, "FAILED")
	if _, err := os.Stat(filepath.Join(home, ".veyops", "workspace", "demo", changed, "proof")); !os.IsNotExist(err) {
		t.Fatal("command used a tampered artifact")
	}

	for _, version := range []int{3, 4} {
		publish(version, []any{}, []any{}, `test "$(cat link)" = release && test "$(cat out/.env)" = local && printf rebuilt > out/readme`, "ALWAYS_KEEP")
		if version == 3 {
			post("preview", object{"version": 3}, 400)
		}
		inputs = object{"parameters": object{"workspaceArtifactId": dirID}}
		post("preview", object{"version": version, "inputs": inputs}, 409)
		inputs = object{"parameters": object{"workspaceArtifactId": wholeID}}
		preview = post("preview", object{"version": version, "inputs": inputs}, 201)
		if at(preview, "simplified", "workspaceSource", "kind") != "HISTORICAL" || at(preview, "simplified", "workspaceSource", "fingerprint") != nil {
			t.Fatal("history preview", preview)
		}
		body = object{"version": version, "inputs": inputs, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": uuid.NewString()}
		rebuilt := settle(body, "SUCCESS")
		check(filepath.Join(home, ".veyops", "workspace", "demo", rebuilt, "out", "readme"), "rebuilt")
		check(filepath.Join(whole, "out", "readme"), "release")
	}
	put("update execution_flow_runs set status='FAILED' where id=?", run)
	post("preview", object{"version": 4, "inputs": inputs}, 409)
}
