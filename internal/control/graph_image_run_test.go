package control

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

// Loopback Engine behind the same pinned SSH endpoint as the workspace.
// Only the Engine is simulated. The owner checks, archive protocol, context
// preparation, SDK requests, receipts and database writes are real.
type graphImageDaemon struct {
	t        *testing.T
	mu       sync.Mutex
	tags     map[string]string
	builds   int
	conflict bool
}

var graphBuiltID = "sha256:" + strings.Repeat("b", 64)

func (f *graphImageDaemon) serve(w http.ResponseWriter, r *http.Request, path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	query := r.URL.Query()
	switch {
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
		if id == "" {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"not found"}`)
			return true
		}
		fmt.Fprintf(w, `{"Id":%q,"Os":"linux","Architecture":"amd64"}`, id)
	case strings.HasSuffix(path, "/tag"):
		name := strings.TrimPrefix(query.Get("repo"), "docker.io/library/")
		if path != "/images/"+graphBuiltID+"/tag" || name != "app" || !strings.HasPrefix(query.Get("tag"), "run-") || f.conflict {
			f.t.Error("unsafe tag", path, query)
		}
		f.tags[name+":"+query.Get("tag")] = graphBuiltID
		w.WriteHeader(201)
	default:
		return false
	}
	return true
}

func (f *graphImageDaemon) check(t *testing.T, q *request, project, server, file string, put func(string, ...any), post func(string, object, int) object, settle func(object, string) string) {
	definition := uuid.NewString()
	put("insert into project_artifact_definitions(id,project_id,name,slug,kind,description,created_at,updated_at) values(?,?,'app','app','DOCKER_IMAGE','',0,1)", definition, project)
	cmd := `set -e
test "$VEYOPS_IMAGE_TAG" = "run-$VEYOPS_FLOW_RUN_ID"
mkdir -p out .git
printf payload > out/readme
printf private > .git/config
printf secret > ignored
printf ignored > .dockerignore
printf "FROM scratch\nCOPY out/readme /app\n" > Dockerfile`
	flow := object{"id": "start", "name": "images", "model": "FLOW_V2", "nodes": []any{
		object{"id": "start", "type": "START", "name": "start", "start": object{"execution": object{"serverId": server}}},
		object{"id": "build", "type": "BUILD", "name": "build", "build": object{"buildCommand": cmd, "dockerfilePath": "Dockerfile"}},
		object{"id": "end", "type": "END", "name": "finish", "finish": object{"artifacts": []any{object{"artifactDefinitionId": definition, "buildNodeId": "build"}, object{"artifactDefinitionId": file}}}},
	}, "edges": []any{object{"from": "start", "to": "build"}, object{"from": "build", "to": "end"}}}
	def := object{"canvas": object{"model": "FLOW_V2"}, "flows": []any{flow}}
	put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,7,7,?,0,'user')", uuid.NewString(), project, encode(def))
	put("update execution_graphs set revision=7,published_version=7 where id=?", project)
	preview := post("preview", object{"version": 7}, 201)
	if len(items(at(preview, "simplified", "finish", "images"))) != 1 {
		t.Fatal("image preview missing", preview)
	}
	body := object{"version": 7, "idempotencyKey": uuid.NewString(), "expectedConfigurationHash": preview["configurationHash"]}
	put("update project_artifact_definitions set updated_at=2 where id=?", definition)
	post("run", body, 409)
	body["expectedConfigurationHash"] = post("preview", object{"version": 7}, 201)["configurationHash"]
	id := settle(body, "SUCCESS")
	var ref, image, phys, recipe string
	if err := q.row("select storage_key,built_image_id,physical_json,image_build_recipe from artifacts where graph_run_id=? and artifact_type='DOCKER_IMAGE' and storage_type='REMOTE_IMAGE' and artifact_definition_id=? and verification_status='AVAILABLE'", id, definition).Scan(&ref, &image, &phys, &recipe); err != nil {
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
	defer f.mu.Unlock()
	if f.builds != 2 {
		t.Fatal("duplicate build", f.builds)
	}
}
