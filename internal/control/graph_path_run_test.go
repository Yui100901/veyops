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
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func TestGraphImageRepository(t *testing.T) {
	id := uuid.NewString()
	for _, name := range []string{"app", "org/team/web-v2", "registry.example:5000/team/web", "localhost:5192/qa/a__b", strings.Repeat("a", 255)} {
		spec, err := definitionFields(object{"kind": "DOCKER_IMAGE", "name": "web", "slug": name})
		if err != nil || spec.slug != name {
			t.Fatalf("definition %q: %v", name, err)
		}
		out := taskworker.GraphImage{ID: id, DefinitionID: id, Name: spec.slug, Source: "BUILT_IN", BuildNodeID: "build"}
		in := taskworker.GraphPath{ID: id, Name: spec.slug, Kind: "DOCKER_IMAGE", RelativePath: "."}
		if !out.Valid() || !in.ValidInput() || out.Reference(id) != name+":run-"+id {
			t.Errorf("cannot produce and consume %q", name)
		}
	}
	for _, name := range []string{"", "team/", "team//web", "../web", "team/web:latest", "team/web@sha256:bad", "host:65536/repo", "host:0/repo", "https://team/web", strings.Repeat("a", 256)} {
		_, err := definitionFields(object{"kind": "DOCKER_IMAGE", "name": "web", "slug": name})
		out := taskworker.GraphImage{ID: id, DefinitionID: id, Name: name, Source: "WORKSPACE"}
		in := taskworker.GraphPath{ID: id, Name: name, Kind: "DOCKER_IMAGE", RelativePath: "."}
		if err == nil || out.Valid() || in.ValidInput() {
			t.Errorf("accepted invalid repository %q", name)
		}
	}
}

// Exercise the real task transport and archive protocol against a disposable
// HOME. Only the SSH daemon is a fixture, on a loopback port with a pinned key.
func TestGraphPathRun(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires GNU tar, find, realpath and flock")
	}
	controlDatabases(t, testGraphPathRun)
}
func testGraphPathRun(t *testing.T, driver, location string) {
	graphPathExercise(t, driver, location, nil)
}

func graphPathExercise(t *testing.T, driver, location string, delivery *deliveryScenario) {
	home := t.TempDir()
	var tamperAfterProbe atomic.Pointer[string]
	fixtureAt := func(home string) *runtimeLogFixture {
		return &runtimeLogFixture{exactCommand: true, unitAction: func(ch ssh.Channel, cmd string) bool {
			run := exec.CommandContext(t.Context(), "bash", "-c", cmd)
			run.Dir = home
			run.Env = append(os.Environ(), "HOME="+home)
			var stderr bytes.Buffer
			run.Stdout, run.Stderr = ch, &stderr
			var after *string
			if strings.Contains(cmd, "private-project") {
				t.Error("secret visible in SSH command")
			}
			if cmd == "bash -s" || cmd == "/bin/sh -s" || strings.HasPrefix(cmd, "bash -c 'IFS= read") {
				raw, err := io.ReadAll(io.LimitReader(ch, 512<<10))
				if err != nil {
					t.Error(err)
					return false
				}
				run.Stdin = bytes.NewReader(raw)
				if p := tamperAfterProbe.Load(); p != nil && bytes.Contains(raw, []byte(*p)) && bytes.Contains(raw, []byte("mode=slot")) {
					after = p
				}
			}
			if err := run.Run(); err != nil && stderr.Len() > 0 {
				t.Log("shell", err, stderr.String())
			}
			if after != nil && tamperAfterProbe.CompareAndSwap(after, nil) {
				if err := os.WriteFile(*after, []byte("changed"), 0600); err != nil {
					t.Error(err)
				}
			}
			code := uint32(run.ProcessState.ExitCode())
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
			return true
		}}
	}
	images := &graphImageDaemon{t: t, tags: map[string]string{}}
	fixture := fixtureAt(home)
	fixture.engineAction = images.serve
	secondHome, secondServer := t.TempDir(), uuid.NewString()
	peerImages := &graphImageDaemon{t: t, tags: map[string]string{}, peer: true}
	var q *request
	var server, token, fp string
	var port int
	user := "ops"
	if delivery != nil {
		user = "deploy"
		pass := uuid.NewString()
		q, _, server, token = setupRuntimeTarget(t, driver, location, user, pass, func(*request) (int, string) {
			return graphCheckoutHost(t, home, pass)
		})
		port, fp = graphCheckoutHost(t, secondHome, pass)
	} else {
		q, _, server, token = setupRuntimeHTTP(t, driver, location, fixture)
		secondFixture := fixtureAt(secondHome)
		secondFixture.engineAction = peerImages.serve
		port, fp = secondFixture.start(t)
	}
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	put("insert into servers(id,name,host,port,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'secondary','127.0.0.1',?,?,'ssh',?,0,0)", secondServer, port, user, fp)
	router := chi.NewRouter()
	modules, err := Modules(strings.Join(availableModules, ","))
	if err != nil {
		t.Fatal(err)
	}
	if delivery != nil {
		delivery.install(t, q)
	}
	q.api.Register(router, modules, "fixture")
	queue := taskworker.NewQueue(q.api.Database)
	queue.Plan = q.api.Plan
	queue.GraphCommands = true
	logDir := t.TempDir()
	worker := taskworker.NewHost(queue, taskworker.SSH(queue, q.api.Vault), logDir, 2)
	worker.ConfigureFiles(q.api.Vault)
	worker.GraphRegistry = q.api.GraphRegistryAuth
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
	service := uuid.NewString()
	put("insert into services(id,project_id,name,slug,runtime_name,service_type,created_at,updated_at) values(?,?,'Site','site','demo.site','CUSTOM',0,0)", service, project)
	put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,'{}',0,0)", project, project)
	for _, d := range [][4]string{{dir, "site", "DIRECTORY", "out"}, {file, "note", "FILE", "out/readme"}, {full, "workspace", "DIRECTORY", "."}} {
		put("insert into project_artifact_definitions(id,project_id,name,slug,kind,relative_path,description,created_at,updated_at) values(?,?,?,?,?,?,'',0,1)", d[0], project, d[1], d[1], d[2], d[3])
	}
	var healthChecks, businessChecks atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			healthChecks.Add(1)
			return
		}
		b, err := os.ReadFile(filepath.Join(secondHome, "active"))
		if r.URL.Path == "/orders" {
			businessChecks.Add(1)
		}
		if err != nil || string(b) != "v1" {
			w.WriteHeader(503)
		}
	}))
	defer endpoint.Close()
	probe := func(path string) string {
		// Exercise a real HTTP request without depending on curl on the test host.
		port := strings.TrimPrefix(endpoint.URL, "http://127.0.0.1:")
		return `bash -ec 'exec 3<>/dev/tcp/127.0.0.1/` + port + `; printf "GET ` + path + ` HTTP/1.0\r\nHost: localhost\r\n\r\n" >&3; read -r proto status reason <&3; test "$status" = 200'`
	}
	f := ruleFixture{q: q, router: router, project: project, server: server, token: token, base: "projects/" + project + "/execution-graph/triggers"}
	setID := uuid.NewString()
	publish := func(version int, inputs, outputs []any, command, retention string) {
		flow := object{"id": "start", "name": "paths", "model": "FLOW_V2", "nodes": []any{
			object{"id": "start", "type": "START", "name": "start", "start": object{"execution": object{"serverId": server}, "artifacts": inputs}},
			object{"id": "shell", "type": "SHELL", "name": "run", "shell": object{"command": command}},
			object{"id": "end", "type": "END", "name": "end", "finish": object{"workspaceRetention": retention, "artifacts": outputs}},
		}, "edges": []any{object{"from": "start", "to": "shell"}, object{"from": "shell", "to": "end"}}}
		if version >= 2 && version <= 6 {
			obj(at(items(flow["nodes"])[0], "start"))["release"] = object{"serviceId": service}
		}
		if version == 92 || version == 93 {
			nodes := items(flow["nodes"])
			start := obj(at(nodes[0], "start"))
			start["parameters"] = []any{object{"kind": "BOOLEAN", "key": "DEPLOY", "defaultValue": false}}
			flow["nodes"] = []any{nodes[0], object{"id": "route", "name": "deploy?", "type": "CONDITION", "condition": object{"parameterKey": "DEPLOY", "value": "true"}}, nodes[1], nodes[2]}
			flow["edges"] = []any{object{"from": "start", "to": "route"}, object{"from": "route", "when": "TRUE", "to": "shell"}, object{"from": "route", "when": "FALSE", "to": "end"}, object{"from": "shell", "to": "end"}}
		}
		if version == 203 {
			start := obj(at(items(flow["nodes"])[0], "start"))
			obj(start["execution"])["serverId"] = secondServer
			start["deployment"] = object{"scope": "release-test", "writeNodeId": "shell", "verificationNodeId": "business"}
			nodes := items(flow["nodes"])
			flow["nodes"] = []any{nodes[0], nodes[1], object{"id": "health", "type": "CHECK", "name": "base health", "shell": object{"command": probe("/health")}}, object{"id": "business", "type": "CHECK", "name": "business check", "shell": object{"command": probe("/orders")}}, nodes[2]}
			flow["edges"] = []any{object{"from": "start", "to": "shell"}, object{"from": "shell", "to": "health"}, object{"from": "health", "to": "business"}, object{"from": "business", "to": "end"}}
		}
		if version == 6 {
			obj(at(items(flow["nodes"])[0], "start"))["environmentEntries"] = []any{
				object{"kind": "SET", "environmentSetId": setID},
				object{"kind": "VARIABLE", "key": "STAGE", "value": "final"},
			}
		}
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
		if version == 5 {
			obj(obj(obj(items(flow["nodes"])[0])["start"])["execution"])["serverId"] = secondServer
			commandNode := obj(items(flow["nodes"])[1])
			commandNode["type"] = "BUILD"
			delete(commandNode, "shell")
			commandNode["build"] = object{"buildCommand": command}
		}
		def := object{"canvas": object{"model": "FLOW_V2"}, "flows": []any{flow}}
		if version == 203 {
			add := func(id, command string, start object, outputs []any) {
				start["execution"] = object{"serverId": server}
				node, finish := id+"-run", id+"-end"
				def["flows"] = append(items(def["flows"]), object{"id": id, "name": id, "model": "FLOW_V2", "nodes": []any{
					object{"id": id, "type": "START", "name": id, "start": start},
					object{"id": node, "type": "SHELL", "name": id + " step", "shell": object{"command": command}},
					object{"id": finish, "type": "END", "name": "end", "finish": object{"workspaceRetention": "ALWAYS_CLEAN", "artifacts": outputs}},
				}, "edges": []any{object{"from": id, "to": node}, object{"from": node, "to": finish}}})
			}
			add("producer", `mkdir out && printf '%s' "$RELEASE" > out/readme`, object{"parameters": []any{object{"key": "RELEASE", "kind": "SELECT", "options": []any{"partial", "v1", "v2"}, "required": true}}}, []any{object{"artifactDefinitionId": dir}})
			add("qa", `cp "$VEYOPS_ARTIFACT_VERSION/readme" "$HOME/qa" && test -s "$HOME/qa"`, object{"artifacts": inputs, "deployment": object{"scope": "stage", "writeNodeId": "qa-run"}}, []any{})
		}
		if delivery != nil && version == 203 {
			delivery.repository(t, &f, def)
		}
		if version == 7 {
			deliver := object{"id": "deliver", "name": "deploy", "model": "FLOW_V2", "nodes": []any{
				object{"id": "deliver", "type": "START", "name": "deploy", "start": object{"execution": object{"serverId": secondServer}, "artifacts": []any{object{"artifactDefinitionId": dir, "source": "UPSTREAM"}}}},
				object{"id": "publish", "type": "SHELL", "name": "deploy", "shell": object{"command": `set -e; mkdir -p "$HOME/releases"; cp -a "$VEYOPS_ARTIFACT_SITE" "$HOME/releases/$VEYOPS_RUN_ID"; ln -s "releases/$VEYOPS_RUN_ID" "$HOME/current.next"; mv -Tf "$HOME/current.next" "$HOME/current"; printf hit >> "$HOME/dispatches"`}},
				object{"id": "health", "type": "CHECK", "name": "verify", "shell": object{"command": `test "$(cat "$HOME/current/readme")" = v5`}},
				object{"id": "finish", "type": "END", "name": "done", "finish": object{"workspaceRetention": "KEEP_ON_FAILURE", "artifacts": []any{}}},
			}, "edges": []any{object{"from": "deliver", "to": "publish"}, object{"from": "publish", "to": "health"}, object{"from": "health", "to": "finish"}}}
			obj(at(items(deliver["nodes"])[0], "start"))["release"] = object{"serviceId": service}
			def["flows"] = append(items(def["flows"]), deliver)
		}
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
		if strings.Contains(w.Body.String(), home) || strings.Contains(w.Body.String(), "ownerToken") || strings.Contains(w.Body.String(), "sourceHostKeyFingerprint") || strings.Contains(w.Body.String(), "sourcePin") {
			t.Fatal("leaked artifact capability")
		}
		return res.Data
	}
	waitRun := func(id, want string) {
		t.Helper()
		// Each run has its own deadline, independent of earlier probes and
		// builds on the two SSH endpoints (especially under -race).
		for until := time.Now().Add(30 * time.Second); time.Now().Before(until); {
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
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatal("worker did not settle")
	}
	protected := func() {
		t.Helper()
		publish(203, []any{object{"artifactDefinitionId": dir, "source": "RUN_PARAMETER", "key": "VERSION"}}, []any{}, `cp "$VEYOPS_ARTIFACT_VERSION/readme" "$HOME/active" && test "$(cat "$HOME/active")" != partial`, "ALWAYS_CLEAN")
		f.server = secondServer
		testProtectedRollback(t, &f, endpoint, server, dir, waitRun, delivery)
		if healthChecks.Load() != 4 || businessChecks.Load() != 4 {
			t.Fatal("wrong number of HTTP checks", healthChecks.Load(), businessChecks.Load())
		}
	}
	if delivery != nil {
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "WEBHOOK")
		put("update users set role='ADMIN' where id='user'")
		put("update servers set automatic_execution_credential_nonce=(select nonce from credentials where id=servers.credential_id) where id=?", server)
		protected()
		delivery.finish(t, &f, home, secondHome)
		return
	}
	settle := func(body object, want string) string {
		t.Helper()
		id := field(post("run", body, 201), "id")
		waitRun(id, want)
		if field(post("run", body, 201), "id") != id {
			t.Fatal("duplicate run")
		}
		return id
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
	conditional := object{"artifactDefinitionId": dir, "source": "RUN_PARAMETER", "key": "VERSION", "consumerNodeId": "shell"}
	publish(92, []any{conditional}, []any{}, "true", "ALWAYS_CLEAN")
	if skip := post("preview", object{"version": 92}, 201); len(items(at(skip, "simplified", "artifactInputs"))) != 0 {
		t.Fatal("excluded branch fetched a version")
	}
	post("preview", object{"version": 92, "inputs": object{"parameters": object{"artifact:VERSION": dirID}}}, 400)
	selected := object{"parameters": object{"input:DEPLOY": true}}
	post("preview", object{"version": 92, "inputs": selected}, 400)
	conditional["defaultArtifactId"] = dirID
	publish(93, []any{conditional}, []any{}, `test "$DEPLOY" = true && test "$(cat "$VEYOPS_ARTIFACT_VERSION/readme")" = release`, "ALWAYS_CLEAN")
	fallback := post("preview", object{"version": 93, "inputs": selected}, 201)
	if row := obj(items(at(fallback, "simplified", "artifactInputs"))[0]); row["artifactId"] != dirID || row["usedDefault"] != true {
		t.Fatal("missing default version", row)
	}
	settle(object{"version": 93, "inputs": selected, "idempotencyKey": "deploy-default", "expectedConfigurationHash": fallback["configurationHash"]}, "SUCCESS")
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
	discovery := func(host string, revision, suppressed int) {
		t.Helper()
		var n int
		err := q.row(`select count(*) from service_runtime_discovery
			where service_id=? and server_id=? and revision=? and attempts=0 and suppressed=?
			and ((suppressed=0 and next_at is not null) or (suppressed=1 and next_at is null))`, service, host, revision, suppressed).Scan(&n)
		if err != nil || n != 1 {
			t.Fatalf("expected discovery on %s at revision %d, suppressed %d: %d %v", host, revision, suppressed, n, err)
		}
	}
	discovery(server, 1, 0)
	request := object{"version": 2, "inputs": inputs}
	batch := post("preview-targets", request, 201)
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	move(directory, directory+".away")
	post("preview", request, 409)
	post("preview-targets", request, 409)
	post("preview-targets/stream", request, 409)
	if field(post("run", body, 201), "id") != delivered {
		t.Fatal("a replay should not require the original inputs")
	}
	body["idempotencyKey"] = "missing"
	post("run", body, 409)
	post("run-targets", object{"version": 2, "inputs": inputs, "expectedConfigurationHash": batch["configurationHash"], "idempotencyKey": "gone"}, 409)
	move(directory+".away", directory)
	if err := os.WriteFile(doc, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	post("preview", request, 409)
	post("run", body, 409)
	// Only the producer, conditional default deployment and selected version were accepted.
	if err := q.row("select count(*) from execution_flow_runs where project_id=?", project).Scan(&count); err != nil || count != 3 {
		t.Fatal("a rejected submission created a run", count, err)
	}
	// Drift after a successful confirmation probe must still fail at the worker.
	if err := os.WriteFile(doc, []byte("release"), 0600); err != nil {
		t.Fatal(err)
	}
	tamperAfterProbe.Store(&doc)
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
		move(whole, whole+".away")
		post("preview", object{"version": version, "inputs": inputs}, 409)
		move(whole+".away", whole)
		preview = post("preview", object{"version": version, "inputs": inputs}, 201)
		if at(preview, "simplified", "workspaceSource", "kind") != "HISTORICAL" || at(preview, "simplified", "workspaceSource", "fingerprint") != nil {
			t.Fatal("history preview", preview)
		}
		body = object{"version": version, "inputs": inputs, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": uuid.NewString()}
		rebuilt := settle(body, "SUCCESS")
		check(filepath.Join(home, ".veyops", "workspace", "demo", rebuilt, "out", "readme"), "rebuilt")
		check(filepath.Join(whole, "out", "readme"), "release")
	}
	// Relay a full workspace, a file and a directory across isolated SSH
	// hosts. A private copy is consumed and the original remains untouched.
	if err := os.WriteFile(doc, []byte("release"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(doc, 0700); err != nil {
		t.Fatal(err)
	}
	publish(5, []any{object{"artifactDefinitionId": dir, "source": "FIXED", "artifactId": dirID}, object{"artifactDefinitionId": file, "source": "FIXED", "artifactId": fileID}}, []any{},
		`test "$(cat link)" = release && test "$(cat out/.env)" = local && test "$(cat "$VEYOPS_ARTIFACT_SITE/readme")" = release && test "$(cat "$VEYOPS_ARTIFACT_NOTE")" = release && test -x "$VEYOPS_ARTIFACT_NOTE" && printf relayed > out/readme`, "ALWAYS_KEEP")
	preview = post("preview", object{"version": 5, "inputs": inputs}, 201)
	body = object{"version": 5, "inputs": inputs, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": uuid.NewString()}
	put("update servers set username='drift' where id=?", server)
	post("run", body, 409)
	put("update servers set username='ops' where id=?", server)
	relayed := settle(body, "SUCCESS")
	check(filepath.Join(secondHome, ".veyops", "workspace", "demo", relayed, "out", "readme"), "relayed")
	// Neither a failed deployment nor successful BUILD-only runs are deployments.
	discovery(server, 1, 0)
	if err := q.row("select count(*) from service_runtime_discovery where service_id=?", service).Scan(&count); err != nil || count != 1 {
		t.Fatal("unexpected discovery on another host", count, err)
	}
	put("update service_runtime_discovery set attempts=2,last_error='unavailable',next_at=null where service_id=?", service)
	check(filepath.Join(whole, "out", "readme"), "release")
	put("update execution_flow_runs set status='FAILED' where id=?", run)
	post("preview", object{"version": 4, "inputs": inputs}, 409)
	put("insert into project_environment_sets(id,project_id,name,created_at,updated_at) values(?,?,'ordered',0,0)", setID, project)
	put("insert into project_environment_set_variables(id,environment_set_id,key,value_text,created_at,updated_at) values('stage',?,'STAGE','first',0,0)", setID)
	put("insert into project_environment_set_variables(id,environment_set_id,key,credential_id,is_secret,created_at,updated_at) values('sensitive',?,'DEMO_SECRET','project',1,0,0)", setID)
	publish(6, []any{}, []any{}, `test "$STAGE" = final && test -n "$DEMO_SECRET" && printf '%s' "$DEMO_SECRET"`, "ALWAYS_KEEP")
	preview = post("preview", object{"version": 6}, 201)
	if strings.Contains(encode(preview), "private-project") || at(preview, "environmentSet", "id") != setID {
		t.Fatal("invalid environment preview")
	}
	body = object{"version": 6, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": "secrets"}
	secretRun := settle(body, "SUCCESS")
	discovery(server, 2, 0)
	put("update service_runtime_discovery set suppressed=1,next_at=null where service_id=?", service)
	body["idempotencyKey"] = "manual-opt-out"
	settle(body, "SUCCESS")
	discovery(server, 2, 1)
	var logKey, payload, raw string
	if err := q.row("select t.log_file_key,t.payload_json,r.inputs_json from tasks t join execution_node_runs n on t.id=n.task_id join execution_flow_runs r on n.run_id=r.id where r.id=? and n.node_type='SHELL'", secretRun).Scan(&logKey, &payload, &raw); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(logDir, logKey))
	if err != nil || strings.Contains(payload+raw+string(log), "private-project") || !strings.Contains(string(log), "[REDACTED]") {
		t.Fatal("missing redacted task output or plaintext persisted", err)
	}
	put("update credentials set nonce='rotated' where id='project'")
	body["idempotencyKey"] = "rotated"
	post("run", body, 409)

	// Verify automatic delivery consumes only the active instance from the
	// linked upstream run, never an older artifact with the same definition.
	t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "UPSTREAM")
	put("update users set role='ADMIN' where id='user'")
	put("update servers set automatic_execution_credential_nonce=(select nonce from credentials where id=servers.credential_id)")
	publish(7, []any{}, []any{object{"artifactDefinitionId": dir}}, `mkdir out && printf v5 > out/readme`, "KEEP_ON_FAILURE")
	cfg := object{"flowId": "deliver", "name": "auto deploy", "kind": "UPSTREAM", "upstreamFlowId": "start", "enabled": true}
	f.post(t, "", cfg, 201)
	buildAndSweep := func() {
		t.Helper()
		preview := post("preview", object{"version": 7}, 201)
		settle(object{"version": 7, "idempotencyKey": uuid.NewString(), "expectedConfigurationHash": preview["configurationHash"]}, "SUCCESS")
		for range 2 {
			if err := q.api.GraphTriggerSweep()(ctx, now()+1000); err != nil {
				t.Fatal(err)
			}
		}
	}
	buildAndSweep()
	var child string
	if err := q.row("select id from execution_flow_runs where trigger_type='UPSTREAM'").Scan(&child); err != nil {
		events, _ := q.rows("select status,error from execution_graph_trigger_events")
		t.Fatal(err, events)
	}
	waitRun(child, "SUCCESS")
	discovery(secondServer, 1, 0)
	discovery(server, 2, 1)
	check(filepath.Join(secondHome, "current", "readme"), "v5")
	check(filepath.Join(secondHome, "dispatches"), "hit")
	put("update project_artifact_definitions set updated_at=3 where id=?", dir)
	buildAndSweep()
	f.count(t, "execution_graph_trigger_events where status='REJECTED'", 1)
	f.count(t, "execution_flow_runs where trigger_type='UPSTREAM'", 1)
	check(filepath.Join(secondHome, "dispatches"), "hit")

	images.check(t, q, project, server, file, put, post, settle, &f, waitRun, secondServer, peerImages)
	testBuiltinTemplateRun(t, f, secondServer, home, secondHome, waitRun)

	// Reproduce two approvals for v2, a broken business endpoint, and a
	// rollback to v1 on the same publication and actual SSH target.
	protected()
}

func scopedMember(t *testing.T, admin *ruleFixture, name string, env releaseEnvironment, run bool) (ruleFixture, string) {
	t.Helper()
	id, token := uuid.NewString(), randomHex(32)
	admin.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at) values(?,?,'x','OPERATOR',0,0)", id, name)
	admin.put(t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values(?,?,?,?,0)", uuid.NewString(), id, tokenHash(token), now()+600000)
	scope := resourceScope{Restricted: true, ProjectIDs: []string{env.ProjectID}, ServerIDs: env.ServerIDs, EnvironmentIDs: []string{env.ID}, Revision: uuid.NewString()}
	if run {
		scope.RunEnvironmentIDs = scope.EnvironmentIDs
	}
	admin.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceUserPrefix+id, encode(scope))
	member := *admin
	member.token = token
	member.server = env.ServerIDs[0]
	return member, id
}

func testProtectedRollback(t *testing.T, admin *ruleFixture, endpoint *httptest.Server, source, definition string, waitRun func(string, string), delivery *deliveryScenario) {
	environment := func(flow, server string) releaseEnvironment {
		env := releaseEnvironment{ID: uuid.NewString(), Name: flow, Revision: uuid.NewString(), ProjectID: admin.project, FlowIDs: []string{flow}, ServerIDs: []string{server}}
		admin.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceEnvironmentPrefix+env.ID, encode(env))
		return env
	}
	build, qa, env := environment("producer", source), environment("qa", source), environment("start", admin.server)
	dev, _ := scopedMember(t, admin, "developer", build, true)
	tester, _ := scopedMember(t, admin, "tester", qa, true)
	f, _ := scopedMember(t, admin, "publisher", env, true)
	reviewer, approver := scopedMember(t, admin, "independent", env, false)
	token := reviewer.token
	policy := releaseProtection{EnvironmentID: env.ID, Revision: uuid.NewString(), ApproverIDs: []string{approver}}
	f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", releaseProtectionPrefix+env.ID, encode(policy))
	body := func(e releaseEnvironment, param, artifact string) object {
		return object{"environmentId": e.ID, "flowId": e.FlowIDs[0], "version": 203, "serverId": e.ServerIDs[0], "inputs": object{"parameters": object{param: artifact}}}
	}
	launch := func(member ruleFixture, b object) string {
		t.Helper()
		p := ruleResponse(t, member.call(t, "POST", "access/preview", b, nil), 200)
		b["idempotencyKey"], b["expectedConfigurationHash"] = uuid.NewString(), p["configurationHash"]
		id := field(ruleResponse(t, member.call(t, "POST", "access/run", b, nil), 201), "runId")
		waitRun(id, "SUCCESS")
		return id
	}
	artifact := func(name string) string {
		t.Helper()
		var run string
		if delivery != nil && name == "v1" {
			run = delivery.push(t, admin)
			waitRun(run, "SUCCESS")
		} else {
			run = launch(dev, body(build, "input:RELEASE", name))
		}
		var id string
		if err := f.q.row("select id from artifacts where graph_run_id=? and artifact_definition_id=?", run, definition).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	partial, v1, v2 := artifact("partial"), artifact("v1"), artifact("v2")
	qaRun := launch(tester, body(qa, "artifact:VERSION", v1))
	choices := func(e releaseEnvironment) string {
		return "access/artifacts?environmentId=" + e.ID + "&serverId=" + e.ServerIDs[0] + "&flowId=" + e.FlowIDs[0] + "&version=203&parameterId=artifact:VERSION"
	}
	qaList := ruleResponse(t, tester.call(t, "GET", choices(qa)+"&filter=CURRENT", nil, nil), 200)
	if findObject(items(qaList["items"]), "id", v1) == nil {
		t.Fatal("missing stage version", qaRun, qaList)
	}
	bad := body(env, "artifact:VERSION", v1)
	for _, member := range []ruleFixture{dev, tester, f, reviewer} {
		ruleResponse(t, member.call(t, "POST", "access/preview", bad, nil), 403)
	}
	ruleResponse(t, f.call(t, "POST", "commands/execute", object{"name": "denied", "confirmed": true, "command": "true", "serverIds": []string{source}}, nil), 403)
	ruleResponse(t, dev.call(t, "GET", choices(env), nil, nil), 403)
	list := func(suffix string) object {
		t.Helper()
		result := ruleResponse(t, f.call(t, "GET", choices(env)+suffix, nil, nil), 200)
		for _, hidden := range []string{source, "/.veyops/", "ownerToken", "credential", "hostKeyFingerprint", "physical_json", "sourcePin"} {
			if strings.Contains(encode(result), hidden) {
				t.Fatal("leaked artifact authority", hidden)
			}
		}
		return result
	}
	if len(items(list("")["items"])) != 0 {
		t.Fatal("source access without permission")
	}
	pathPolicy := "access/artifact-sources/" + env.ID
	ruleResponse(t, f.call(t, "PUT", pathPolicy, object{}, nil), 403)
	sources := ruleResponse(t, admin.call(t, "GET", pathPolicy, nil, nil), 200)
	grant := func(deliver bool) {
		t.Helper()
		b := object{"revision": sources["revision"], "environmentRevision": env.Revision, "version": 203, "rules": []any{object{"flowId": "start", "definitionId": definition, "sourceServerId": source, "sourceFlowId": "producer", "deliver": deliver}}}
		sources = ruleResponse(t, admin.call(t, "PUT", pathPolicy, b, nil), 200)
		ruleResponse(t, admin.call(t, "PUT", pathPolicy, b, nil), 409)
	}
	grant(false)
	read := findObject(items(list("&q=" + v1)["items"]), "id", v1)
	if read["runId"] == nil || read["digest"] == nil || read["reason"] == nil || read["runNumber"] == nil {
		t.Fatal("bad metadata", read)
	}
	ruleResponse(t, f.call(t, "POST", "access/preview", bad, nil), 403)
	grant(true)
	first := list("&limit=1")
	if len(items(first["items"])) != 1 || first["nextCursor"] == nil || len(items(list("&cursor=" + field(first, "nextCursor"))["items"])) != 2 {
		t.Fatal("unstable pagination", first)
	}
	if choice := findObject(items(list("&filter=AVAILABLE")["items"]), "id", v1); choice == nil || choice["reason"] != nil {
		t.Fatal("unavailable valid version", choice)
	}
	check := func(want int) {
		t.Helper()
		response, err := endpoint.Client().Get(endpoint.URL)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("business endpoint returned %d, want %d", response.StatusCode, want)
		}
	}
	approve := func(artifact string) string {
		t.Helper()
		b := object{"environmentId": env.ID, "flowId": "start", "version": 203, "serverId": f.server, "inputs": object{"parameters": object{"artifact:VERSION": artifact}}}
		p := ruleResponse(t, f.call(t, "POST", "access/preview", b, nil), 200)
		if p["baseline"] == nil || len(items(p["artifactIds"])) != 1 || items(p["artifactIds"])[0] != artifact || len(items(p["artifactFingerprints"])) != 1 {
			t.Fatalf("incomplete plan %v", p)
		}
		b["reason"], b["expectedConfigurationHash"], b["idempotencyKey"] = "verify isolated deployment", p["configurationHash"], uuid.NewString()
		id := field(ruleResponse(t, f.call(t, "POST", "access/approvals", b, nil), 201), "id")
		ruleResponse(t, f.call(t, "POST", "access/approvals/"+id+"/decision", object{"decision": "APPROVE"}, nil), 403)
		ruleResponse(t, f.call(t, "POST", "access/approvals/"+id+"/decision", object{"decision": "APPROVE"}, map[string]string{"Cookie": "veyops_session=" + token}), 200)
		return id
	}
	execute := func(id string, want int) string {
		t.Helper()
		r := ruleResponse(t, f.call(t, "POST", "access/approvals/"+id+"/execute", object{}, nil), want)
		run := field(r, "runId")
		if want == 201 {
			waitRun(run, "SUCCESS")
		}
		return run
	}
	outcome := func(run, want string) runledger.Result {
		t.Helper()
		result, err := runledger.ReadResult(t.Context(), f.q.db(), run)
		if err != nil || result.Verification != want {
			t.Fatalf("%s got %+v want %s: %v", run, result, want, err)
		}
		return result
	}
	outcome(qaRun, "UNCONFIGURED")

	// A caller may bypass the picker. Recheck stored verification and
	// lifecycle at preview and again when consuming the approval.
	changed := approve(v1)
	f.put(t, "update artifacts set verification_status='CHANGED' where id=?", v1)
	if findObject(items(list("&q=" + v1)["items"]), "id", v1)["reason"] == nil {
		t.Fatal("changed version pickable")
	}
	ruleResponse(t, f.call(t, "POST", "access/preview", bad, nil), 409)
	execute(changed, 409)
	f.put(t, "update artifacts set verification_status='AVAILABLE', pruned_at=1 where id=?", v1)
	if len(items(list("&q=" + v1 + "&filter=AVAILABLE")["items"])) != 0 {
		t.Fatal("pruned version pickable")
	}
	ruleResponse(t, f.call(t, "POST", "access/preview", bad, nil), 409)
	execute(changed, 409)
	f.put(t, "update artifacts set pruned_at=null where id=?", v1)
	revoked := approve(v1)
	grant(false)
	execute(revoked, 409)
	grant(true)
	execute(revoked, 409)
	if delivery != nil {
		expired := approve(v1)
		delivery.expireApproval(t, admin, expired)
		execute(expired, 409)
		requests := ruleResponse(t, f.call(t, "GET", "access/approvals", nil, nil), 200)
		if findObject(items(requests["items"]), "id", expired)["status"] != "EXPIRED" {
			t.Fatal("approval expired but still actionable")
		}
		f.count(t, "execution_flow_runs where project_id=? and flow_id='start'", 0, f.project)
	}
	initialRequest := approve(v1)
	initial := execute(initialRequest, 201)
	outcome(initial, "PASSED")
	check(200)
	active := findObject(items(list("&filter=CURRENT")["items"]), "id", v1)
	if active == nil || active["digest"] != read["digest"] || active["digest"] != findObject(items(qaList["items"]), "id", v1)["digest"] {
		t.Fatal("wrong delivered artifact", active)
	}
	stale := approve(v2)
	brokenRequest := approve(v2)
	broken := field(ruleResponse(t, f.call(t, "POST", "access/approvals/"+brokenRequest+"/execute", object{}, nil), 201), "runId")
	waitRun(broken, "FAILED")
	f.count(t, "execution_node_runs where run_id=? and node_id='health' and status='SUCCESS'", 1, broken)
	f.count(t, "execution_node_runs where run_id=? and node_id='business' and status='FAILED'", 1, broken)
	check(503)
	result := outcome(broken, "FAILED")
	if !result.Applied || result.Unknown || result.PreviousVerified != initial || result.Restores != "" || result.RevertedBy != "" {
		t.Fatal("false rollback", result)
	}
	if findObject(items(list("&filter=CURRENT")["items"]), "id", v2) == nil || findObject(items(list("&filter=VERIFIED")["items"]), "id", v1) == nil {
		t.Fatal("current version confused with verified")
	}
	standby, uid := scopedMember(t, admin, "standby", env, false)
	standbyScope := resourceScope{Restricted: true, Revision: uuid.NewString(), ProjectIDs: []string{f.project}, ServerIDs: []string{f.server}, EnvironmentIDs: []string{env.ID}, HistoryEnvironmentIDs: []string{env.ID}}
	f.put(t, "update system_settings set value_json=? where key=?", encode(standbyScope), resourceUserPrefix+uid)
	for _, actor := range []ruleFixture{f, reviewer, standby} {
		history := ruleResponse(t, actor.call(t, "GET", "access/history/"+broken, nil, nil), 200)
		if at(history, "failure", "nodeId") != "business" || at(history, "deployment", "verification") != "FAILED" || history["approvalId"] != brokenRequest || at(history, "deployment", "previousVerified") != initial || strings.Contains(encode(history), "GET /orders") || strings.Contains(encode(history), source) {
			t.Fatal("unsafe history or missing result", history)
		}
		if actor.token == standby.token {
			ruleResponse(t, actor.call(t, "POST", "access/preview", bad, nil), 403)
			continue
		}
		requests := ruleResponse(t, actor.call(t, "GET", "access/approvals", nil, nil), 200)
		row := findObject(items(requests["items"]), "id", brokenRequest)
		if row["status"] != "EXECUTED" || at(row, "result", "status") != "FAILED" || at(row, "result", "current") != true || at(row, "result", "recoverable") != true || at(row, "result", "verification") != "FAILED" || at(row, "result", "previousVerified") != initial {
			t.Fatal("misleading approval result", row)
		}
	}
	ruleResponse(t, dev.call(t, "GET", "access/history/"+broken, nil, nil), 404)
	for filter, want := range map[string]string{"CURRENT": broken, "VERIFIED": initial} {
		page := ruleResponse(t, f.call(t, "GET", "access/history?environmentId="+env.ID+"&filter="+filter, nil, nil), 200)
		if len(items(page["items"])) != 1 || at(items(page["items"])[0], "id") != want {
			t.Fatal(filter, page)
		}
	}
	restoreRequest := approve(v1)
	for _, actor := range []ruleFixture{dev, tester, reviewer, standby} {
		ruleResponse(t, actor.call(t, "POST", "access/approvals/"+restoreRequest+"/execute", object{}, nil), 403)
	}
	f.count(t, "execution_flow_runs where project_id=? and version=203 and flow_id='start'", 2, f.project)
	restored := execute(restoreRequest, 201)
	if delivery != nil {
		delivery.proof["qaRun"] = qaRun
		delivery.proof["v1Digest"] = read["digest"]
		delivery.proof["buildArtifact"] = v1
		delivery.proof["failedArtifact"] = v2
		delivery.proof["initial"] = delivery.evidence(t, admin, initialRequest, initial)
		delivery.proof["broken"] = delivery.evidence(t, admin, brokenRequest, broken)
		delivery.proof["rollback"] = delivery.evidence(t, admin, restoreRequest, restored)
	}
	if outcome(restored, "PASSED").Restores != initial || outcome(broken, "FAILED").RevertedBy != restored {
		t.Fatal("missing rollback provenance")
	}
	check(200)
	execute(stale, 409)
	check(200)
	f.count(t, "execution_flow_runs where project_id=? and version=203 and flow_id='start'", 3, f.project)
	f.count(t, "execution_flow_runs where project_id=? and version=203 and flow_id='producer'", 3, f.project)
	f.count(t, "audit_logs where action='artifact.deliver' and details_json like ? and details_json like ? and details_json like ?", 3, "%"+source+"%", "%"+f.server+"%", "%requestId%")
	failed := ruleResponse(t, f.call(t, "POST", "access/approvals/"+approve(partial)+"/execute", object{}, nil), 201)
	id := field(failed, "runId")
	waitRun(id, "FAILED")
	check(503)
	unknown := ruleResponse(t, admin.call(t, "GET", "access/deployments/unknown", nil, nil), 200)
	target := findObject(items(unknown["items"]), "runId", id)
	if target == nil {
		t.Fatal("lost unknown outcome", unknown)
	}
	b := object{"environmentId": env.ID, "flowId": "start", "version": 203, "serverId": f.server, "inputs": object{"parameters": object{"artifact:VERSION": v1}}}
	ruleResponse(t, f.call(t, "POST", "access/preview", b, nil), 409)
	fix := object{"key": target["key"], "revision": target["revision"], "note": "old process stopped, observed partial write"}
	path := "access/deployments/" + id + "/reconcile"
	ruleResponse(t, f.call(t, "POST", path, fix, map[string]string{"Cookie": "veyops_session=" + token}), 403)
	ruleResponse(t, admin.call(t, "POST", path, fix, nil), 200)
	ruleResponse(t, admin.call(t, "POST", path, fix, nil), 409)
	execute(approve(v1), 201)
	check(200)
}
