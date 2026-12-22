package control

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the private repository's real LFS batch and download endpoints.
// git-lfs is used only by the fixture publisher, never by the build step.
func TestGiteaLFS(t *testing.T) {
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("private Gitea upload requires git-lfs")
	}
	g := newGiteaFixture(t)
	repo := g.post(t, "/user/repos", object{"name": "assets", "private": true, "default_branch": "main"})
	clone := g.base + "/pilot/assets.git"
	if repo["clone_url"] != clone || repo["private"] != true {
		t.Fatal("expected an isolated private Gitea repository")
	}
	dir := t.TempDir()
	git := func(args ...string) { t.Helper(); g.git(t, dir, args...) }
	git("init", "-q", "-b", "main")
	git("remote", "add", "origin", clone)
	git("lfs", "install", "--local")
	git("lfs", "track", "*.bin")
	data := bytes.Repeat([]byte{0, 1, 26, 13, 10, 222}, 1<<19)
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if err := os.WriteFile(filepath.Join(dir, "sample.bin"), data, 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".gitattributes", "sample.bin")
	git("commit", "-qm", "LFS sample")
	read := fixtureGit(t, dir)
	revision := read("rev-parse", "HEAD")
	pointer := fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d", digest, len(data))
	if read("show", "HEAD:sample.bin") != pointer {
		t.Fatal("fixture did not commit the expected LFS pointer")
	}
	git("push", "-q", "origin", "main")
	controlDatabases(t, func(t *testing.T, driver, location string) {
		p := newPilotGraph(t, driver, location)
		p.worker(t)
		register := func(path string, input object) object {
			t.Helper()
			w := p.call(t, "POST", path, input, nil)
			if strings.Contains(w.Body.String(), g.password) {
				t.Fatal("fixture credential in API response")
			}
			return ruleResponse(t, w, 201)
		}
		key := register("credentials", object{"name": "Gitea sample", "type": "GIT_PASSWORD", "secret": object{"username": "pilot", "password": g.password}})
		r := register("projects/"+p.project+"/repositories", object{"name": "assets", "provider": "GITEA", "cloneUrl": clone, "credentialId": key["id"]})
		source := object{"id": "code", "repositoryId": r["id"], "ref": object{"kind": "COMMIT", "value": revision}, "lfs": true}
		pilotCheckout(p, source, fmt.Sprintf(`test "$(wc -c < assets/sample.bin)" -eq %d && test "$(sha256sum assets/sample.bin | cut -d' ' -f1)" = %s`, len(data), digest))
		run := p.run(t, "SUCCESS")
		sources := items(at(run, "simplified", "sources"))
		if len(sources) != 1 || at(sources[0], "lfs", "complete") != true || at(sources[0], "lfs", "bytes") != float64(len(data)) || strings.Contains(encode(run), g.password) {
			t.Fatal("expected a complete, credential-free LFS receipt")
		}
		t.Logf("private Gitea LFS commit=%s bytes=%d sha256=%s", revision, len(data), digest)
	})
}
