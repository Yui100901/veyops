package gitmetadata

import (
	"errors"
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

func TestPushReview(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git fixture unavailable")
	}
	dir := t.TempDir()
	fixture := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=git@example.test", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=git@example.test")
		b, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("git fixture %v: %s", e, b)
		}
		return strings.TrimSpace(string(b))
	}
	fixture("init", "-b", "main", "repo")
	if err = os.MkdirAll(filepath.Join(dir, "repo", "src"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"app.ts", "second.js", "exec.ts"} {
		if err = os.WriteFile(filepath.Join(dir, "repo", "src", f), []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Symlink("app.ts", filepath.Join(dir, "repo", "src", "link.ts")); err != nil {
		t.Skip("symlink fixture unavailable")
	}
	fixture("-C", "repo", "add", ".")
	fixture("-C", "repo", "update-index", "--chmod=+x", "src/exec.ts")
	fixture("-C", "repo", "commit", "-m", "first")
	sha := fixture("-C", "repo", "rev-parse", "HEAD")
	fixture("clone", "--bare", "repo", "test.git")
	fixture("--git-dir=test.git", "config", "http.receivepack", "true")
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
	var writes, checks atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, _ := r.BasicAuth()
		if u != "account" || p != "fixture-token" {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/test.git/git-receive-pack" {
			writes.Add(1)
		}
		backend.ServeHTTP(w, r)
	}))
	defer srv.Close()
	remote := Repository{URL: srv.URL + "/test.git", User: "account", Password: "fixture-token"}
	id := uuid.NewString()
	change := []ReviewFile{{"src/app.ts", "first change\n"}, {"src/second.js", "second change\n"}}
	check := func() error { checks.Add(1); return nil }
	if _, err := remote.PushReview(t.Context(), "main", strings.Repeat("a", 40), id, "Fix", change, check); !errors.Is(err, ErrReviewBase) {
		t.Fatal("stale base", err)
	}
	for _, name := range []string{"src/missing.ts", "src/link.ts", "src/exec.ts"} {
		if _, err := remote.PushReview(t.Context(), "main", sha, id, "Fix", []ReviewFile{{name, "new"}}, check); !errors.Is(err, ErrReviewFile) {
			t.Fatal("unsafe file", name, err)
		}
	}
	if _, err := remote.PushReview(t.Context(), "main", sha, id, "Fix", []ReviewFile{{"src/app.ts", "old"}}, check); !errors.Is(err, ErrReviewUnchanged) {
		t.Fatal("unchanged", err)
	}
	if _, err := remote.PushReview(t.Context(), "main", sha, id, "Fix", change, func() error { return errors.New("revoked") }); err == nil || writes.Load() != 0 {
		t.Fatal("revoked command wrote to remote", err)
	}
	commit, err := remote.PushReview(t.Context(), "main", sha, id, "Fix", change, check)
	if err != nil {
		t.Fatal(err)
	}
	branch := "veyops-ai/" + id
	if fixture("--git-dir=test.git", "rev-parse", branch) != commit || fixture("--git-dir=test.git", "rev-parse", branch+"^") != sha ||
		fixture("--git-dir=test.git", "rev-parse", "main") != sha || fixture("--git-dir=test.git", "show", branch+":src/app.ts") != "first change" ||
		fixture("--git-dir=test.git", "show", branch+":src/second.js") != "second change" {
		t.Fatal("wrong remote tree")
	}
	change[0].Content = "overwrite"
	if _, err := remote.PushReview(t.Context(), "main", sha, id, "overwrite", change, check); err == nil || writes.Load() != 1 || checks.Load() != 1 {
		t.Fatal("not create-only", writes.Load(), checks.Load(), err)
	}
}
