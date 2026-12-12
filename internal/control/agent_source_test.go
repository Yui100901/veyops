package control

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestAgentSourceChanges(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("local Git fixture unavailable")
	}
	controlDatabases(t, testAgentSourceChanges)
}

func testAgentSourceChanges(t *testing.T, driver, location string) {
	f := newRuleFixture(t, driver, location)
	q := f.q
	q.user = User{ID: "u", Role: "ADMIN"}
	git, _ := exec.LookPath("git")
	dir := t.TempDir()
	fixture := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=git@example.test", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=git@example.test")
		b, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("git fixture %v %s", e, b)
		}
		return strings.TrimSpace(string(b))
	}
	fixture("init", "-b", "main", "repo")
	if err := os.MkdirAll(filepath.Join(dir, "repo", "src"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "repo", "src", "app.ts"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	fixture("-C", "repo", "add", ".")
	fixture("-C", "repo", "commit", "-m", "base")
	base := fixture("-C", "repo", "rev-parse", "HEAD")
	fixture("clone", "--bare", "repo", "org/test.git")
	fixture("--git-dir=org/test.git", "config", "http.receivepack", "true")
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
	const token = "fixture-token-for-source"
	var requests, pulls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method == "POST" && r.URL.Path == "/api/v1/repos/org/test/pulls" {
			var payload object
			if r.Header.Get("Authorization") != "token "+token || json.NewDecoder(r.Body).Decode(&payload) != nil ||
				payload["base"] != "main" || !strings.HasPrefix(field(payload, "head"), "veyops-ai/") || !strings.Contains(field(payload, "body"), "src/app.ts") || strings.Contains(encode(payload), token) {
				t.Error("invalid pull request")
				w.WriteHeader(400)
				return
			}
			if pulls.Add(1) > 1 {
				w.WriteHeader(500)
				return
			}
			io.WriteString(w, `{"number":42,"html_url":"https://wrong.invalid/pulls/1"}`)
			return
		}
		if u, p, ok := r.BasicAuth(); !ok || u != "user" || p != token {
			w.WriteHeader(401)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	defer remote.Close()
	credential, repo := uuid.NewString(), uuid.NewString()
	v, err := q.api.Vault.Seal(map[string]string{"username": "user", "token": token})
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'repo','GIT_TOKEN',?,?,?,'u',0,0)", credential, v.Ciphertext, v.Nonce, v.Tag)
	f.put(t, "insert into repositories(id,project_id,name,provider,clone_url,credential_id,created_at,updated_at) values(?,?,'repo','GITEA',?,?,0,0)", repo, f.project, remote.URL+"/org/test.git", credential)
	args := object{"projectId": f.project, "repositoryId": repo, "baseBranch": "main", "baseCommit": base, "title": "Repair demo", "description": "Review these edits"}
	if draft, err := agentSourceDraft(args); err != nil || draft["draftOnly"] != true {
		t.Fatal(draft, err)
	}
	delete(args, "description")
	for _, name := range []string{"../src/app.ts", ".github/workflows/build.yml", "src/config/default.ts", "src/secret.ts", "client/private/key.go", "docs/symlink"} {
		args["files"] = []any{object{"path": name, "content": "new"}}
		if _, err := q.prepareAgentSource("publish_source_branch", args); err == nil {
			t.Fatal("accepted path", name)
		}
	}
	args["files"] = []any{object{"path": "src/app.ts", "content": token}}
	if _, err := q.prepareAgentSource("publish_source_branch", args); err == nil {
		t.Fatal("accepted repository token")
	}
	args["files"] = []any{object{"path": "src/app.ts", "content": "new"}}
	prepared, err := q.prepareAgentSource("publish_source_branch", args)
	if err != nil {
		t.Fatal(err)
	}
	again, err := q.prepareAgentSource("publish_source_branch", obj(prepared["payload"]))
	if err != nil || encode(again) != encode(prepared) || strings.Contains(encode(prepared), token) || requests.Load() != 0 {
		t.Fatal("impure preparation", err)
	}
	if _, err = q.executeAgentSource(prepared, func() error { return errors.New("denied") }); err == nil || requests.Load() != 0 {
		t.Fatal("guard bypass")
	}
	guard := func() error { return nil }
	result, err := q.executeAgentSource(prepared, guard)
	if err != nil {
		t.Fatal(err)
	}
	receipt := obj(result["sourceChange"])
	if receipt["kind"] != "SOURCE_BRANCH" || fixture("--git-dir=org/test.git", "rev-parse", "main") != base || fixture("--git-dir=org/test.git", "show", field(receipt, "branch")+":src/app.ts") != "new" {
		t.Fatal("unexpected branch result")
	}
	delete(args, "files")
	args["branch"], args["commitSha"] = receipt["branch"], receipt["commitSha"]
	q.user.ID = "other"
	if _, err := q.prepareAgentSource("open_pull_request", args); err == nil {
		t.Fatal("accepted another actor's branch")
	}
	q.user.ID = "u"
	pull, err := q.prepareAgentSource("open_pull_request", args)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			local := *q
			_, err := local.executeAgentSource(pull, guard)
			var p *problem
			if err != nil && (!errors.As(err, &p) || p.status != 409) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	replay, err := q.executeAgentSource(pull, guard)
	if err != nil || at(replay, "sourceChange", "url") != remote.URL+"/org/test/pulls/42" || pulls.Load() != 1 {
		t.Fatal("PR replay", err, replay, pulls.Load())
	}
	f.count(t, "audit_logs where action='ai.source.pull_request_requested'", 1)
	f.count(t, "audit_logs where details_json like ?", 0, "%"+token+"%")
	f.put(t, "update credentials set status='DISABLED' where id=?", credential)
	if _, err := q.executeAgentSource(pull, guard); err == nil {
		t.Fatal("accepted revoked Git identity")
	}
}
