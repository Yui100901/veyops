package gitmetadata

import (
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSmartHTTPMetadata(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git fixture unavailable")
	}
	for _, alg := range []string{"sha1", "sha256"} {
		t.Run(alg, func(t *testing.T) {
			dir := t.TempDir()
			fixture := func(args ...string) string {
				cmd := exec.Command(git, args...)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=git@example.test", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=git@example.test")
				b, e := cmd.CombinedOutput()
				if e != nil {
					t.Fatalf("git fixture: %v: %s", e, b)
				}
				return strings.TrimSpace(string(b))
			}
			fixture("init", "--object-format="+alg, "-b", "main", "repo")
			fixture("-C", "repo", "commit", "--allow-empty", "-m", "first")
			if e := os.WriteFile(filepath.Join(dir, "repo", ".env"), []byte("FIRST=hidden\nMULTI=\"value\nNO_EXPORT=private\n\"\nSECOND=123\n"), 0600); e != nil {
				t.Fatal(e)
			}
			fixture("-C", "repo", "add", ".env")
			fixture("-C", "repo", "commit", "-m", "changed fixture-token")
			sha := fixture("-C", "repo", "rev-parse", "HEAD")
			fixture("clone", "--bare", "repo", "test.git")
			fixture("--git-dir=test.git", "config", "uploadpack.allowFilter", "true")
			backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u, p, _ := r.BasicAuth()
				if u != "account" || p != "fixture-token" {
					w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
					w.WriteHeader(401)
					return
				}
				backend.ServeHTTP(w, r)
			}))
			defer h.Close()
			remote := Repository{URL: h.URL + "/test.git", User: "account", Password: "fixture-token"}
			commits, e := remote.History(t.Context(), "main", sha, 5)
			if e != nil || len(commits) != 2 || commits[0].SHA != sha || commits[0].Subject != "changed [REDACTED]" {
				t.Fatalf("history: %+v %v", commits, e)
			}
			files, e := remote.EnvironmentFiles(t.Context(), sha)
			if e != nil || len(files) != 1 || files[0].Path != ".env" || strings.Join(files[0].Keys, ",") != "FIRST,MULTI,SECOND" {
				t.Fatalf("files: %+v %v", files, e)
			}
		})
	}
}
