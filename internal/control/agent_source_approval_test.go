package control

import (
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestSourceProposalApproval(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("requires Git HTTP fixture")
	}
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		q := f.q
		q.token = f.token
		dir := t.TempDir()
		run := func(args ...string) string {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), git, args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=git@example.test", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=git@example.test")
			b, e := cmd.CombinedOutput()
			if e != nil {
				t.Fatal(e, string(b))
			}
			return strings.TrimSpace(string(b))
		}
		run("init", "-b", "main", "repo")
		if err := os.MkdirAll(filepath.Join(dir, "repo", "src"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "repo", "src", "app.ts"), []byte("export const a = 1"), 0600); err != nil {
			t.Fatal(err)
		}
		run("-C", "repo", "add", ".")
		run("-C", "repo", "commit", "-m", "initial")
		sha := run("-C", "repo", "rev-parse", "HEAD")
		run("clone", "--bare", "repo", "org/app.git")
		run("--git-dir=org/app.git", "config", "http.receivepack", "true")
		var writes atomic.Int32
		backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
				writes.Add(1)
			}
			backend.ServeHTTP(w, r)
		}))
		defer srv.Close()
		project, repo, cred := uuid.NewString(), uuid.NewString(), uuid.NewString()
		sealed, err := q.api.Vault.Seal(map[string]string{"username": "fixture", "token": "git-fixture-private"})
		if err != nil {
			t.Fatal(err)
		}
		f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'git','GIT_TOKEN',?,?,?,'u',1,1)", cred, sealed.Ciphertext, sealed.Nonce, sealed.Tag)
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'review','review','u',1,1)", project)
		f.put(t, "insert into repositories(id,project_id,name,provider,credential_id,clone_url,created_at,updated_at) values(?,?,'repo','GITEA',?,?,1,1)", repo, project, cred, srv.URL+"/org/app.git")
		f.post(t, "providers", object{"name": "test", "model": "fixture", "baseUrl": "https://example.invalid", "apiKey": "fixture_key", "enabled": true}, 201)
		c := f.post(t, "conversations", object{"mode": "CONFIRM", "title": "review"}, 201)
		turn, err := q.startChat(chatInput{conversation: field(c, "id"), text: "review"})
		if err != nil {
			t.Fatal(err)
		}
		args := object{"projectId": project, "repositoryId": repo, "baseBranch": "main", "baseCommit": sha, "title": "Correct value", "files": []any{object{"path": "src/app.ts", "content": "export const a = 2"}}}
		call := agentToolCall{ID: "change"}
		call.Function.Name, call.Function.Arguments = "publish_source_branch", encode(args)
		before, err := turn.dispatch(q, call)
		if err != nil || turn.proposal == nil || writes.Load() != 0 || strings.Contains(encode(turn.proposal), "git-fixture-private") {
			t.Fatal("invalid proposal", err, before)
		}
		if again, err := turn.dispatch(q, call); err != nil || again != before {
			t.Fatal("proposal replay", err)
		}
		path := "proposals/" + field(turn.proposal, "id") + "/confirm"
		f.put(t, "update credentials set status='DISABLED' where id=?", cred)
		if r := f.do("POST", path, object{}); r.Code < 400 || r.Code >= 500 || writes.Load() != 0 {
			t.Fatal("credential revocation", r.Code)
		}
		f.put(t, "update credentials set status='ACTIVE' where id=?", cred)
		result := f.post(t, path, object{}, 201)
		replay := f.post(t, path, object{}, 201)
		branch := field(obj(result["sourceChange"]), "branch")
		if !strings.HasPrefix(branch, "veyops-ai/") || encode(result["sourceChange"]) != encode(replay["sourceChange"]) || writes.Load() != 1 ||
			run("--git-dir=org/app.git", "rev-parse", "main") != sha || run("--git-dir=org/app.git", "show", branch+":src/app.ts") != "export const a = 2" {
			t.Fatal("invalid branch or duplicate write", writes.Load())
		}
	})
}
