package control

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/moby/moby/api/pkg/authconfig"
)

// Loopback Engine behind the same pinned SSH endpoint as the workspace.
// Only the Engine is simulated. The owner checks, archive protocol, context
// preparation, SDK requests, receipts and database writes are real.
type graphImageDaemon struct {
	t                  *testing.T
	mu                 sync.Mutex
	tags               map[string]string
	builds             int
	conflict           bool
	conflictAfterProbe bool
	peer               bool
	loads              int
	pushes             int
	pulls              int
	drift              bool
}

const graphRegistryPath = "registry.test/team/app"

const graphManifestBody = `{"schemaVersion":2,"layers":[]}`

var graphManifest = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(graphManifestBody)))

const graphTestConfig = `{"os":"linux","architecture":"amd64","rootfs":{"type":"layers","diff_ids":[]}}`

var graphBuiltID = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(graphTestConfig)))

func (f *graphImageDaemon) serve(w http.ResponseWriter, r *http.Request, path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	query := r.URL.Query()
	switch {
	case path == "/info" && f.peer:
		fmt.Fprint(w, `{"ID":"second"}`)
	case path == "/images/get":
		if query.Get("names") != graphBuiltID || f.peer {
			f.t.Error("unbound export", query)
		}
		w.Header().Set("Content-Type", "application/x-tar")
		tw := tar.NewWriter(w)
		config := graphBuiltID[7:] + ".json"
		for name, text := range map[string]string{config: graphTestConfig, "manifest.json": fmt.Sprintf(`[{"Config":%q,"Layers":[],"RepoTags":[]}]`, config)} {
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(text))}); err != nil {
				f.t.Error(err)
			}
			if _, err := io.WriteString(tw, text); err != nil {
				f.t.Error(err)
			}
		}
		if err := tw.Close(); err != nil {
			f.t.Error(err)
		}
	case path == "/images/load":
		body, err := io.ReadAll(io.LimitReader(r.Body, 16384))
		if err != nil || !f.peer || !strings.Contains(string(body), graphTestConfig) {
			f.t.Error("bad relay", err)
		}
		f.tags[graphBuiltID] = graphBuiltID
		f.loads++
		fmt.Fprintln(w, `{"stream":"Loaded image"}`)
	case path == "/images/create":
		auth, err := authconfig.Decode(r.Header.Get("X-Registry-Auth"))
		if err != nil || auth == nil || auth.Password != "graph-registry-secret" || query.Get("fromImage") != graphRegistryPath ||
			query.Get("tag") != graphManifest || !f.peer {
			f.t.Error("unverified digest pull")
		}
		f.tags[graphRegistryPath+"@"+graphManifest] = graphBuiltID
		f.tags[graphBuiltID] = graphBuiltID
		f.pulls++
		fmt.Fprintln(w, `{"status":"Downloaded"}`)
	case path == "/images/"+graphRegistryPath+"/push":
		auth, err := authconfig.Decode(r.Header.Get("X-Registry-Auth"))
		if err != nil || auth == nil || auth.Username != "build" || auth.Password != "graph-registry-secret" || auth.ServerAddress != "registry.test" ||
			f.tags[graphRegistryPath+":"+query.Get("tag")] != graphBuiltID {
			f.t.Error("unverified push credentials or tag")
		}
		f.pushes++
		fmt.Fprintf(w, "{\"aux\":{\"Digest\":%q}}\n", graphManifest)
	case strings.HasPrefix(path, "/distribution/"+graphRegistryPath+":run-") && strings.HasSuffix(path, "/json"):
		digest := graphManifest
		if f.drift {
			digest = graphBuiltID
		}
		fmt.Fprintf(w, `{"Descriptor":{"digest":%q}}`, digest)
	case path == "/version":
		fmt.Fprint(w, `{"Os":"linux","Arch":"amd64"}`)
	case path == "/build":
		ref := query.Get("t")
		if r.Method != "POST" || query.Get("dockerfile") != "Dockerfile" || !strings.HasPrefix(ref, "veyops-build/") {
			f.t.Error("unbound image build", query)
		}
		tr := tar.NewReader(r.Body)
		seen := map[string]bool{}
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				f.t.Error(err)
				break
			}
			if strings.Contains(h.Name, ".git") || strings.Contains(h.Name, ".veyops") || h.Name == "ignored" {
				f.t.Error("unfiltered context", h.Name)
			}
			seen[h.Name] = true
		}
		if !seen["Dockerfile"] || !seen["out/readme"] {
			f.t.Error("incomplete context", seen)
		}
		f.tags[ref] = graphBuiltID
		f.builds++
		fmt.Fprintf(w, "{\"stream\":\"PRIVATE_DAEMON_OUTPUT\"}\n{\"aux\":{\"ID\":%q}}\n", graphBuiltID)
	case strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
		ref := strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json")
		id := f.tags[ref]
		if f.conflict && strings.HasPrefix(ref, "app:run-") {
			id = "sha256:" + strings.Repeat("a", 64)
		}
		if f.conflictAfterProbe && strings.HasPrefix(ref, "app:run-") {
			f.conflict, f.conflictAfterProbe = true, false
		}
		if id == "" {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"not found"}`)
			return true
		}
		fmt.Fprintf(w, `{"Id":%q,"Os":"linux","Architecture":"amd64"}`, id)
	case strings.HasSuffix(path, "/tag"):
		name := strings.TrimPrefix(query.Get("repo"), "docker.io/library/")
		if path != "/images/"+graphBuiltID+"/tag" || (name != "app" && name != graphRegistryPath) || !strings.HasPrefix(query.Get("tag"), "run-") || f.conflict {
			f.t.Error("unsafe tag", path, query)
		}
		f.tags[name+":"+query.Get("tag")] = graphBuiltID
		w.WriteHeader(201)
	default:
		return false
	}
	return true
}

func (f *graphImageDaemon) check(t *testing.T, q *request, project, server, file string, put func(string, ...any), post func(string, object, int) object, settle func(object, string) string, rules *ruleFixture, waitRun func(string, string), second string, peer *graphImageDaemon) {
	definition := uuid.NewString()
	put("insert into project_artifact_definitions(id,project_id,name,slug,kind,description,created_at,updated_at) values(?,?,'app','app','DOCKER_IMAGE','',0,1)", definition, project)
	cmd := `set -e
test "$VEYOPS_IMAGE_TAG" = "run-$VEYOPS_FLOW_RUN_ID"
case "$VEYOPS_ARTIFACT_APP" in veyops-build/"$VEYOPS_FLOW_RUN_ID"/*) ;; *) exit 1 ;; esac
mkdir -p out .git
printf payload > out/readme
printf private > .git/config
printf secret > ignored
printf ignored > .dockerignore
printf "FROM scratch\nCOPY out/readme /app\n" > Dockerfile`
	flow := object{"id": "start", "name": "images", "model": "FLOW_V2", "nodes": []any{
		object{"id": "start", "type": "START", "name": "start", "start": object{"execution": object{"serverId": server}, "artifacts": []any{object{"artifactDefinitionId": definition, "source": "CURRENT"}}}},
		object{"id": "build", "type": "BUILD", "name": "build", "build": object{"buildCommand": cmd, "dockerfilePath": "Dockerfile"}},
		object{"id": "end", "type": "END", "name": "finish", "finish": object{"artifacts": []any{object{"artifactDefinitionId": definition, "buildNodeId": "build"}, object{"artifactDefinitionId": file}}}},
	}, "edges": []any{object{"from": "start", "to": "build"}, object{"from": "build", "to": "end"}}}
	def := object{"canvas": object{"model": "FLOW_V2"}, "flows": []any{flow}}
	put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,8,8,?,0,'user')", uuid.NewString(), project, encode(def))
	put("update execution_graphs set revision=8,published_version=8 where id=?", project)
	preview := post("preview", object{"version": 8}, 201)
	if len(items(at(preview, "simplified", "finish", "images"))) != 1 {
		t.Fatal("image preview missing", preview)
	}
	body := object{"version": 8, "idempotencyKey": uuid.NewString(), "expectedConfigurationHash": preview["configurationHash"]}
	put("update project_artifact_definitions set updated_at=2 where id=?", definition)
	post("run", body, 409)
	body["expectedConfigurationHash"] = post("preview", object{"version": 8}, 201)["configurationHash"]
	id := settle(body, "SUCCESS")
	var ref, image, phys, recipe, instance string
	if err := q.row("select storage_key,built_image_id,physical_json,image_build_recipe,id from artifacts where graph_run_id=? and artifact_type='DOCKER_IMAGE' and storage_type='REMOTE_IMAGE' and artifact_definition_id=? and verification_status='AVAILABLE'", id, definition).Scan(&ref, &image, &phys, &recipe, &instance); err != nil {
		t.Fatal(err)
	}
	var inputs rebuildRecipe
	if ref != "app:run-"+id || image != graphBuiltID || !strings.Contains(phys, graphBuiltID) || json.Unmarshal([]byte(recipe), &inputs) != nil ||
		inputs.Dockerfile != "Dockerfile" || inputs.ContextPath != "." || len(inputs.Digest) != 64 || inputs.BuildArgs == nil {
		t.Fatal("bad graph image receipt", ref, image, phys, recipe)
	}
	count := func(run string, want int) {
		t.Helper()
		var n int
		if err := q.row("select count(*) from artifacts where graph_run_id=?", run).Scan(&n); err != nil || n != want {
			t.Fatal(n, err)
		}
	}
	count(id, 2)
	f.mu.Lock()
	f.conflict = true
	f.mu.Unlock()
	body["idempotencyKey"] = uuid.NewString()
	count(settle(body, "NEEDS_ATTENTION"), 0)
	f.mu.Lock()
	f.conflict = false
	builds := f.builds
	f.mu.Unlock()
	if builds != 2 {
		t.Fatal("duplicate build", builds)
	}
	consume := func(name, source, cmd string) object {
		return object{"id": name, "name": name, "model": "FLOW_V2", "nodes": []any{
			object{"id": name, "type": "START", "name": name, "start": object{"execution": object{"serverId": server}, "artifacts": []any{object{"artifactDefinitionId": definition, "key": "VERSION", "source": source}}}},
			object{"id": "verify", "type": "CHECK", "name": "verify", "shell": object{"command": cmd}},
			object{"id": "finish", "type": "END", "name": "finish"},
		}, "edges": []any{object{"from": name, "to": "verify"}, object{"from": "verify", "to": "finish"}}}
	}
	publish := func(version int, flows ...any) {
		doc := object{"canvas": object{"model": "FLOW_V2"}, "flows": flows}
		put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,?,?,?,0,'user')", uuid.NewString(), project, version, version, encode(doc))
		put("update execution_graphs set revision=?,published_version=? where id=?", version, version, project)
	}
	publish(9, consume("start", "RUN_PARAMETER", `test "$VEYOPS_ARTIFACT_APP" = "$VEYOPS_ARTIFACT_VERSION" && test "$VEYOPS_ARTIFACT_APP" = `+ref))
	input := object{"parameters": object{"artifact:VERSION": instance}}
	preview = post("preview", object{"version": 9, "inputs": input}, 201)
	body = object{"version": 9, "inputs": input, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": uuid.NewString()}
	settle(body, "SUCCESS")
	f.mu.Lock()
	f.conflict = true
	f.mu.Unlock()
	body["idempotencyKey"] = uuid.NewString()
	post("preview", object{"version": 9, "inputs": input}, 409)
	post("run", body, 409)
	f.mu.Lock()
	f.conflict, f.conflictAfterProbe = false, true
	f.mu.Unlock()
	settle(body, "FAILED")
	f.mu.Lock()
	f.conflict = false
	f.mu.Unlock()

	publish(10, flow, consume("ship", "UPSTREAM", `case "$VEYOPS_ARTIFACT_APP" in app:run-*) test -n "$VEYOPS_TRIGGERED_AT" ;; *) exit 1 ;; esac`))
	rules.post(t, "", object{"flowId": "ship", "name": "ship image", "kind": "UPSTREAM", "upstreamFlowId": "start", "enabled": true}, 201)
	preview = post("preview", object{"version": 10}, 201)
	producer := settle(object{"version": 10, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": uuid.NewString()}, "SUCCESS")
	for range 2 {
		if err := q.api.GraphTriggerSweep()(t.Context(), now()+1000); err != nil {
			t.Fatal(err)
		}
	}
	var child, snapshot string
	if err := q.row("select id,inputs_json from execution_flow_runs where flow_id='ship' and trigger_type='UPSTREAM'").Scan(&child, &snapshot); err != nil || !strings.Contains(snapshot, "app:run-"+producer) {
		events, _ := q.rows("select status,error from execution_graph_trigger_events")
		t.Fatal("unverified image event", err, events)
	}
	waitRun(child, "SUCCESS")
	rules.count(t, "execution_flow_runs where flow_id='ship' and trigger_type='UPSTREAM'", 1)

	// The first read must transfer and verify the immutable source. A
	// second read should inspect the matching tag without another load.
	remote := consume("start", "RUN_PARAMETER", `test "$VEYOPS_ARTIFACT_APP" = `+ref)
	obj(at(items(remote["nodes"])[0], "start", "execution"))["serverId"] = second
	publish(11, remote)
	preview = post("preview", object{"version": 11, "inputs": input}, 201)
	for range 2 {
		settle(object{"version": 11, "inputs": input, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": uuid.NewString()}, "SUCCESS")
	}
	peer.mu.Lock()
	if peer.loads != 1 || peer.tags[ref] != graphBuiltID {
		t.Fatal("invalid relay or cache", peer.loads, peer.tags)
	}
	peer.mu.Unlock()
	// The verified destination does not need the original source tag.
	f.mu.Lock()
	delete(f.tags, ref)
	f.mu.Unlock()
	post("preview", object{"version": 11, "inputs": input}, 201)
	f.mu.Lock()
	f.tags[ref] = graphBuiltID
	f.mu.Unlock()

	registry, credential := uuid.NewString(), uuid.NewString()
	secret, err := q.api.Vault.Seal(map[string]string{"username": "build", "password": "graph-registry-secret"})
	if err != nil {
		t.Fatal(err)
	}
	put("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'push','DOCKER_REGISTRY',?,?,?,'user',0,0)", credential, secret.Ciphertext, secret.Nonce, secret.Tag)
	put("insert into registries(id,name,registry_url,credential_id,created_at) values(?,'push','registry.test',?,0)", registry, credential)
	output := obj(items(at(items(flow["nodes"])[2], "finish", "artifacts"))[0])
	output["pushRegistryId"], output["pushRepository"] = registry, "team/app"
	publish(12, flow)
	preview = post("preview", object{"version": 12}, 201)
	if strings.Contains(encode(preview), "graph-registry-secret") || strings.Contains(encode(preview), secret.Nonce) {
		t.Fatal("registry credentials exposed")
	}
	body = object{"version": 12, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": uuid.NewString()}
	put("update credentials set nonce='changed' where id=?", credential)
	post("run", body, 409)
	put("update credentials set nonce=? where id=?", secret.Nonce, credential)
	run := settle(body, "SUCCESS")
	var snapshotJSON, published string
	if err := q.row("select physical_json,id from artifacts where graph_run_id=? and registry_id=?", run, registry).Scan(&snapshotJSON, &published); err != nil || !strings.Contains(snapshotJSON, graphRegistryPath+"@"+graphManifest) {
		t.Fatal("missing push receipt", snapshotJSON, err)
	}
	f.mu.Lock()
	f.drift = true
	f.mu.Unlock()
	body["idempotencyKey"] = uuid.NewString()
	count(settle(body, "NEEDS_ATTENTION"), 0)
	f.mu.Lock()
	pushes := f.pushes
	f.mu.Unlock()
	if pushes != 2 {
		t.Fatal("unexpected push count", pushes)
	}
	// The registry can fill a missing tag. It cannot overwrite a conflicting
	// destination, even when its digest matches the published receipt.
	q.api.RegistryTransport = fleetRegistryMock(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.Host != "registry.test" || r.URL.Path != "/v2/team/app/manifests/"+graphManifest {
			t.Errorf("unexpected registry request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(graphManifestBody))}, nil
	})
	local := consume("start", "RUN_PARAMETER", "true")
	publish(13, local)
	input = object{"parameters": object{"artifact:VERSION": published}}
	args := object{"version": 13, "inputs": input}
	tag := "app:run-" + run
	f.mu.Lock()
	delete(f.tags, tag)
	f.mu.Unlock()
	preview = post("preview", args, 201)
	f.mu.Lock()
	f.tags[tag] = "sha256:" + strings.Repeat("a", 64)
	f.mu.Unlock()
	post("preview", args, 409)
	post("run", object{"version": 13, "inputs": input, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": uuid.NewString()}, 409)
	f.mu.Lock()
	f.tags[tag] = graphBuiltID
	f.mu.Unlock()
	peer.mu.Lock()
	delete(peer.tags, graphBuiltID)
	peer.tags[tag] = "sha256:" + strings.Repeat("b", 64)
	peer.mu.Unlock()
	remote = consume("start", "RUN_PARAMETER", `test "$VEYOPS_ARTIFACT_APP" = app:run-`+run)
	obj(at(items(remote["nodes"])[0], "start", "execution"))["serverId"] = second
	publish(14, remote)
	args["version"] = 14
	post("preview", args, 409)
	peer.mu.Lock()
	delete(peer.tags, tag)
	peer.mu.Unlock()
	preview = post("preview", args, 201)
	settle(object{"version": 14, "inputs": input, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": uuid.NewString()}, "SUCCESS")
	peer.mu.Lock()
	defer peer.mu.Unlock()
	if peer.loads != 1 || peer.pulls != 1 || peer.tags["app:run-"+run] != graphBuiltID {
		t.Fatal("unexpected registry pull", peer.pulls, peer.loads)
	}

}
