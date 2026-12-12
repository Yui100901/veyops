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
			for _, name := range []string{"web", "node_modules/demo", "fixture-token"} {
				if e := os.MkdirAll(filepath.Join(dir, "repo", name), 0700); e != nil {
					t.Fatal(e)
				}
				if e := os.WriteFile(filepath.Join(dir, "repo", name, "package.json"), []byte(`{"scripts":{"build":"private-command","private-command":"echo hidden"},"dependencies":{"vite":"private-url","private-package":"*"}}`), 0600); e != nil {
					t.Fatal(e)
				}
			}
			if e := os.Symlink(".env", filepath.Join(dir, "repo", "Dockerfile")); e != nil {
				t.Fatal(e)
			}
			fixture("-C", "repo", "add", ".")
			fixture("-C", "repo", "commit", "-m", "changed fixture-token")
			sha := fixture("-C", "repo", "rev-parse", "HEAD")
			fixture("clone", "--bare", "repo", "test.git")
			fixture("--git-dir=test.git", "config", "uploadpack.allowFilter", "true")
			backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u, p, _ := r.BasicAuth()
				want := "fixture-token"
				if strings.HasPrefix(r.URL.Path, "/second.git/") {
					want = "backend-token"
				}
				if u != "account" || p != want {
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
			manifests, e := remote.BuildFiles(t.Context(), sha)
			if e != nil || len(manifests) != 1 || manifests[0].Path != "web/package.json" || strings.Join(manifests[0].Scripts, ",") != "build" || strings.Join(manifests[0].Frameworks, ",") != "vite" {
				t.Fatalf("build files: %+v %v", manifests, e)
			}
			// Move the advertised branch after preview. Both workspace placements
			// must still refer to the old bytes, even with different history depth.
			fixture("-C", "repo", "commit", "--allow-empty", "-m", "next")
			fixture("-C", "repo", "push", "../test.git", "main")
			fixture("--git-dir=test.git", "config", "uploadpack.allowReachableSHA1InWant", "true")
			fixture("clone", "--bare", "repo", "second.git")
			secondSHA := fixture("-C", "repo", "rev-parse", "HEAD")
			second := Repository{URL: h.URL + "/second.git", User: "account", Password: "backend-token"}
			fixture("-C", "repo", "commit", "--allow-empty", "-m", "advanced again")
			fixture("-C", "repo", "push", "../second.git", "main")
			fixture("--git-dir=second.git", "config", "uploadpack.allowReachableSHA1InWant", "true")
			for _, tc := range []struct {
				source       Repository
				sha, subject string
				name         string
				full         bool
			}{{remote, sha, "changed [REDACTED]", "frontend", false}, {second, secondSHA, "next", "backend", true}} {
				dst := filepath.Join(dir, tc.name)
				result, e := tc.source.Checkout(t.Context(), dst, tc.sha, tc.full)
				if e != nil || result.CommitSHA != tc.sha || result.Shallow == tc.full || result.Subject != tc.subject {
					t.Fatalf("checkout: %+v %v", result, e)
				}
				if fixture("-C", dst, "rev-parse", "HEAD") != tc.sha {
					t.Fatal("ref drift")
				}
				if _, e := os.Stat(filepath.Join(dst, ".env")); e != nil {
					t.Fatal(e)
				}
				if _, e := tc.source.Checkout(t.Context(), dst, tc.sha, tc.full); e == nil {
					t.Fatal("adopted an existing worktree")
				}
			}
			bad := filepath.Join(dir, "bad")
			if _, e := remote.Checkout(t.Context(), bad, strings.Repeat("a", len(sha)), false); e == nil {
				t.Fatal("unknown commit succeeded")
			}
			if _, e := os.Lstat(bad); !os.IsNotExist(e) {
				t.Fatal("left a partial checkout")
			}

		})
	}
}
