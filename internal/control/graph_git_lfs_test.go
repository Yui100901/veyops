package control

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

// A real upload-pack serves committed pointers. Vary only the LFS actions
// to exercise authorization, content verification and failure receipts.
func TestGitLFS(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil || runtime.GOOS != "linux" {
		t.Skip("Git/Unix target required")
	}
	controlDatabases(t, func(t *testing.T, driver, location string) {
		p := newPilotGraph(t, driver, location)
		p.worker(t)
		dir := t.TempDir()
		run := fixtureGit(t, dir)
		run("init", "-b", "main", "App.git")
		content := bytes.Repeat([]byte{0, 1, 26, 13, 10, 222}, 18000)
		oid := fmt.Sprintf("%x", sha256.Sum256(content))
		pointer := fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n", oid, len(content))
		write := func(name, data string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, "App.git", name), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
		write(".gitattributes", "*.bin filter=lfs diff=lfs merge=lfs -text\n")
		write("file.bin", pointer)
		run("-C", "App.git", "add", ".")
		run("-C", "App.git", "commit", "-m", "data")
		var mode atomic.Value
		mode.Store("ok")
		var external, batches, downloads atomic.Int32
		alien := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { external.Add(1); w.WriteHeader(401) }))
		defer alien.Close()
		key, download := uuid.NewString(), "Bearer "+uuid.NewString()
		backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
		const prefix = "/App.git/info/lfs/objects/"
		main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == prefix+oid {
				downloads.Add(1)
				if r.Header.Get("Authorization") != download || r.Method != "GET" {
					t.Error("download did not use the scoped action")
					w.WriteHeader(401)
					return
				}
				switch mode.Load() {
				case "redirect":
					http.Redirect(w, r, alien.URL, http.StatusFound)
				case "lost":
					w.WriteHeader(404)
				case "damaged":
					w.Write(bytes.Repeat([]byte{1}, len(content)))
				default:
					w.Write(content)
				}
				return
			}
			_, pass, ok := r.BasicAuth()
			if !ok || pass != key {
				w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
				w.WriteHeader(401)
				return
			}
			if r.URL.Path == prefix+"batch" {
				batches.Add(1)
				var req struct {
					Operation string
					Objects   []struct {
						OID  string
						Size int
					}
				}
				if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Operation != "download" || len(req.Objects) != 1 || req.Objects[0].OID != oid || req.Objects[0].Size != len(content) {
					t.Error("invalid LFS request")
				}
				action := object{"href": "http://" + r.Host + prefix + oid, "header": object{"Authorization": download}}
				item := object{"oid": oid, "size": len(content), "actions": object{"download": action}}
				switch mode.Load() {
				case "foreign":
					action["href"] = alien.URL + prefix + oid
				case "other repo":
					action["href"] = "http://" + r.Host + "/Other.git/info/lfs/objects/" + oid
				case "missing":
					item["error"] = object{"code": 404, "message": key}
				case "wrong size":
					item["size"] = 1
				case "headers":
					action["header"] = object{"Cookie": key}
				case "custom":
					action["href"] = "http://" + r.Host + prefix + oid + "?sig=" + key
				}
				json.NewEncoder(w).Encode(object{"objects": []object{item}})
				return
			}
			if !strings.HasPrefix(r.URL.Path, "/App.git/") {
				external.Add(1)
				w.WriteHeader(401)
				return
			}
			backend.ServeHTTP(w, r)
		}))
		defer main.Close()
		repo, _ := p.privateRepo(t, "App", main.URL+"/App.git", key)
		source := object{"id": "code", "repositoryId": repo, "ref": object{"kind": "BRANCH", "value": "main"}}
		pilotCheckout(p, source, "grep -q '^oid sha256:' App/file.bin")
		p.run(t, "SUCCESS")
		if batches.Load() != 0 || downloads.Load() != 0 {
			t.Fatal("LFS ran without opt-in")
		}
		source["lfs"] = true
		pilotCheckout(p, source, "test $(sha256sum App/file.bin | cut -d' ' -f1) = "+oid)
		p.publish(t)
		public := func(v object) {
			t.Helper()
			if raw := encode(v); strings.Contains(raw, key) || strings.Contains(raw, download) || strings.Contains(raw, "pointerSha") {
				t.Fatal("LFS secrets in API")
			}
		}
		preview := func(code int) object {
			t.Helper()
			v := p.post(t, "flows/start/preview", object{"version": 1}, code)
			public(v)
			return v
		}
		for _, bad := range []string{"foreign", "other repo", "missing", "wrong size", "headers", "custom"} {
			mode.Store(bad)
			preview(400)
		}
		if downloads.Load() != 0 || external.Load() != 0 {
			t.Fatal("contacted an unapproved action")
		}
		for _, bad := range []string{"redirect", "lost", "damaged"} {
			mode.Store(bad)
			v := p.run(t, "FAILED")
			public(v)
			if at(items(at(v, "simplified", "sources"))[0], "lfs", "complete") != false {
				t.Fatal("unverified file marked complete")
			}
		}
		if external.Load() != 0 {
			t.Fatal("followed LFS redirect")
		}
		mode.Store("ok")
		v := p.run(t, "SUCCESS")
		public(v)
		if s := items(at(v, "simplified", "sources"))[0]; at(s, "lfs", "complete") != true || at(s, "lfs", "bytes") != float64(len(content)) {
			t.Fatal("LFS receipt", s)
		}
		write(".lfsconfig", "[lfs]\nurl = "+alien.URL+"\n")
		run("-C", "App.git", "add", ".lfsconfig")
		run("-C", "App.git", "commit", "-m", "override")
		preview(400)
		if external.Load() != 0 {
			t.Fatal("followed repository override")
		}
	})
}
