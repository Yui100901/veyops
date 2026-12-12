package control

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/Yui100901/veyops/internal/workspace"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func rebuildRepository(t *testing.T) (string, string, func()) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git fixture unavailable")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=git@example.test", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=git@example.test")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-b", "main", "rebuild.git")
	commit := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, "rebuild.git", "Dockerfile"), []byte("FROM scratch\nCOPY release.txt /release.txt\nLABEL version="+name+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "rebuild.git", "release.txt"), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		run("-C", "rebuild.git", "add", "Dockerfile", "release.txt")
		run("-C", "rebuild.git", "commit", "-m", name)
	}
	commit("first")
	run("-C", "rebuild.git", "tag", "-a", "v1", "-m", "release")
	sha := run("-C", "rebuild.git", "rev-parse", "HEAD")
	server := httptest.NewServer(&cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}})
	t.Cleanup(server.Close)
	return server.URL + "/rebuild.git", sha, func() { commit("next") }
}

func startRebuildWorker(t *testing.T, f *artifactFixture) {
	t.Helper()
	queue := taskworker.NewQueue(f.q.api.Database)
	queue.ImageRebuilds = true
	h := taskworker.NewHost(queue, nil, f.root, 2)
	h.ImageRebuild = f.q.api.RebuildImage
	h.Connections = f.q.api.Connections
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

func waitRebuild(t *testing.T, f *artifactFixture, task, want string) {
	t.Helper()
	end := time.Now().Add(15 * time.Second)
	for {
		var status, reason string
		err := f.q.row("select status,coalesce(error_summary,'') from tasks where id=?", task).Scan(&status, &reason)
		if err != nil {
			t.Fatal(err)
		}
		if status == want {
			return
		}
		if status != "RUNNING" && status != "PENDING" || time.Now().After(end) {
			t.Fatalf("task %s %s want %s", status, reason, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRebuildNative(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newArtifactFixture(t, driver, location)
		router := chi.NewRouter()
		f.q.api.Register(router, map[string]bool{"image-rebuilds": true}, "test")
		f.router = router
		server, definition, repo, set := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		clone, sha, advance := rebuildRepository(t)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,default_branch,created_at,updated_at) values(?,?,'rebuild',?,'main',0,0)", repo, f.project, clone)
		f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,created_at,updated_at) values(?,?,'Image','release','DOCKER_IMAGE','',0,0)", definition, f.project)
		f.put(t, "insert into project_environment_sets(id,project_id,name,created_at,updated_at) values(?,?,'vars',0,0)", set, f.project)
		f.put(t, "insert into project_environment_set_variables(id,environment_set_id,key,value_text,created_at,updated_at) values('var',?,'FLAG','value-only-for-engine',0,0)", set)
		old, id := "sha256:"+strings.Repeat("1", 64), "sha256:"+strings.Repeat("2", 64)
		var builds atomic.Int32
		var tagged atomic.Value
		tagged.Store("")
		engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("API-Version", "1.48")
			w.Header().Set("Content-Type", "application/json")
			path := strings.TrimPrefix(r.URL.Path, "/v1.48")
			switch {
			case path == "/_ping":
				fmt.Fprint(w, "OK")
			case path == "/info":
				fmt.Fprint(w, `{"ID":"test-engine","Architecture":"x86_64"}`)
			case path == "/version":
				fmt.Fprint(w, `{"Os":"linux","Arch":"amd64","ApiVersion":"1.48"}`)
			case path == "/build" && r.Method == "POST":
				if !strings.Contains(r.URL.Query().Get("buildargs"), "value-only-for-engine") {
					t.Error("missing args")
				}
				data, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Contains(data, []byte("version=first")) || bytes.Contains(data, []byte("version=next")) || bytes.Contains(data, []byte(".git/")) {
					t.Error("wrong snapshot")
				}
				tagged.Store(r.URL.Query().Get("t"))
				builds.Add(1)
				fmt.Fprintf(w, "{\"stream\":\"value-only-for-engine\"}\n{\"aux\":{\"ID\":%q}}\n", id)
			case strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
				name := strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json")
				selected := old
				if name != old {
					if name != tagged.Load().(string) {
						w.WriteHeader(404)
						fmt.Fprint(w, `{"message":"missing"}`)
						return
					}
					selected = id
				}
				fmt.Fprintf(w, `{"Id":%q,"Os":"linux","Architecture":"amd64"}`, selected)
			default:
				t.Error("unexpected engine call", path)
				w.WriteHeader(500)
			}
		}))
		port, fp := (&runtimeLogFixture{}).forwardEngine(t, engine)
		cred, err := f.q.api.Vault.Seal(map[string]string{"password": "private-host"})
		if err != nil {
			t.Fatal(err)
		}
		f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values('ssh','key','SSH_PASSWORD',?,?,?,'u',0,0)", cred.Ciphertext, cred.Nonce, cred.Tag)
		f.put(t, "insert into servers(id,name,host,port,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'builder','127.0.0.1',?,'ops','ssh',?,0,0)", server, port, fp)
		path := "projects/" + f.project + "/image-rebuilds/"
		input := object{"serverId": server, "imageId": old, "definitionId": definition, "mode": "GIT", "repositoryId": repo, "revisionType": "TAG", "revision": "v1", "buildArgs": []object{{"name": "BUILD", "key": "FLAG", "environmentSetId": set}}}
		preview := func() object {
			out := f.post(t, path+"preview", input, 201)
			if len(items(out["sources"])) != 1 || obj(items(out["sources"])[0])["commitSha"] != sha || strings.Contains(encode(out), "value-only-for-engine") || out["engineId"] != "test-engine" || out["platform"] != "linux/amd64" {
				t.Fatalf("preview %v", out)
			}
			return out
		}
		run := func(plan object, accepted bool, status int) string {
			out := f.post(t, path+field(plan, "id")+"/execute", object{"acceptBuildArgChanges": accepted}, status)
			return field(out, "taskId")
		}
		drift := preview()
		run(drift, false, 409)
		f.put(t, "update project_environment_sets set revision=revision+1 where id=?", set)
		run(drift, true, 409)
		input["revisionType"], input["revision"] = "BRANCH", "main"
		changed := preview()
		f.put(t, "update repositories set updated_at=updated_at+1 where id=?", repo)
		run(changed, true, 409)
		current := preview()
		advance()
		task := run(current, true, 201)
		if task == "" || task != run(current, true, 201) {
			t.Fatal("lost idempotency")
		}
		startRebuildWorker(t, f)
		waitRebuild(t, f, task, "SUCCESS")
		var artifact, raw string
		err = f.q.row(`select a.id,t.payload_json||t.result_json||a.image_build_recipe from tasks t join pipeline_runs r on r.task_id=t.id join artifacts a on a.pipeline_run_id=r.id join artifact_sources s on s.artifact_id=a.id where t.id=? and s.repository_id=? and s.commit_sha=? and a.built_image_id=? and a.rebuilt_from_image_id=? and a.artifact_definition_id=? and a.storage_key=?`, task, repo, sha, id, old, definition, current["reference"]).Scan(&artifact, &raw)
		if err != nil || strings.Contains(raw, "value-only-for-engine") || strings.Contains(raw, "private-host") || builds.Load() != 1 {
			t.Fatal("missing or unsafe receipt", err, builds.Load())
		}
		next := f.post(t, path+"preview", object{"artifactId": artifact}, 201)
		if len(items(next["buildArgChanges"])) != 0 || field(next, "oldImageId") != id {
			t.Fatalf("history %v", next)
		}
		f.put(t, "update project_environment_sets set revision=revision+1 where id=?", set)
		drift = f.post(t, path+"preview", object{"artifactId": artifact}, 201)
		if len(items(drift["buildArgChanges"])) != 1 || obj(items(drift["buildArgChanges"])[0])["kind"] != "CHANGED" {
			t.Fatal("missing drift")
		}
		run(drift, false, 409)
		testRebuildWorkspace(t, f, path, server, definition, old, &builds)
	})
}

func testRebuildWorkspace(t *testing.T, f *artifactFixture, path, server, definition, old string, builds *atomic.Int32) {
	t.Helper()
	run, artifact := uuid.NewString(), uuid.NewString()
	f.put(t, "insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g',?,1,'{}',0,0)", f.project)
	f.put(t, "insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values('v','g',1,1,'{}',0,'u')")
	f.put(t, `insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at)
 values(?,?,'g',1,'f','Build','u','key','h','h','{}','SUCCESS',1)`, run, f.project)
	dir := t.TempDir()
	content := []byte("FROM scratch\nLABEL version=first\n")
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), content, 0600); err != nil {
		t.Fatal(err)
	}
	tree, err := workspace.Directory(t.Context(), dir, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	var data bytes.Buffer
	z := gzip.NewWriter(&data)
	tw := tar.NewWriter(z)
	if err = tw.WriteHeader(&tar.Header{Name: "./Dockerfile", Mode: 0644, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err = tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if tw.Close() != nil || z.Close() != nil {
		t.Fatal("archive")
	}
	if err = os.MkdirAll(filepath.Join(f.root, "artifacts"), 0700); err != nil {
		t.Fatal(err)
	}
	key := run + ".tar.gz"
	file := filepath.Join(f.root, "artifacts", key)
	if err = os.WriteFile(file, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	physical := object{"location": "BUILDER_PATH", "kind": "DIRECTORY", "sha256": tree.SHA256, "sizeBytes": tree.SizeBytes, "workspace": object{"runId": run}}
	f.put(t, `insert into artifacts(id,project_id,service_id,artifact_type,artifact_kind,storage_type,storage_key,checksum,size_bytes,created_at,graph_run_id,physical_json)
 values(?,?,?,'FILE','DIRECTORY','LOCAL_FILE',?,?,?,1,?,?)`, artifact, f.project, f.service, key, fmt.Sprintf("%x", sha256.Sum256(data.Bytes())), data.Len(), run, encode(physical))
	input := object{"serverId": server, "imageId": old, "definitionId": definition, "mode": "WORKSPACE", "workspaceId": artifact}
	preview := f.post(t, path+"preview", input, 201)
	if preview["workspaceId"] != artifact || preview["contextSha"] == "" {
		t.Fatal(preview)
	}
	if b, err := os.ReadFile(file); err != nil || !bytes.Equal(data.Bytes(), b) {
		t.Fatal("original was modified", err)
	}
	if err = os.WriteFile(file, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	f.post(t, path+"preview", input, 409)
	task := f.post(t, path+field(preview, "id")+"/execute", object{}, 201)
	waitRebuild(t, f, field(task, "taskId"), "FAILED")
	if builds.Load() != 1 {
		t.Fatal("engine called with changed workspace")
	}
}
