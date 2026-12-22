package control

import (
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

func (p *pilotGraph) privateRepo(t *testing.T, name, url, token string) (string, string) {
	t.Helper()
	key, id := uuid.NewString(), uuid.NewString()
	env, err := p.q.api.Vault.Seal(map[string]string{"username": "git", "token": token})
	if err != nil {
		t.Fatal(err)
	}
	p.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,?,'GIT_TOKEN',?,?,?,'u',0,0)", key, key, env.Ciphertext, env.Nonce, env.Tag)
	p.put(t, "insert into repositories(id,project_id,name,clone_url,credential_id,default_branch,created_at,updated_at) values(?,?,?,?,?,'main',0,0)", id, p.project, name, url, key)
	return id, key
}

func TestGitSubmodules(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil || runtime.GOOS != "linux" {
		t.Skip("Git and Unix SSH target required")
	}
	controlDatabases(t, func(t *testing.T, driver, location string) {
		dir := t.TempDir()
		run := fixtureGit(t, dir)
		var childRequests, otherRequests atomic.Int32
		var denied atomic.Bool
		parentSecret, childSecret := uuid.NewString(), uuid.NewString()
		backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
		host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			want := parentSecret
			rejected := false
			switch {
			case strings.HasPrefix(r.URL.Path, "/Lib.git/"):
				want = childSecret
				childRequests.Add(1)
				rejected = denied.Load()
			case !strings.HasPrefix(r.URL.Path, "/App.git/"):
				otherRequests.Add(1)
				w.WriteHeader(401)
				return
			}
			_, secret, ok := r.BasicAuth()
			if ok && secret != want {
				t.Error("wrong credential sent to repository")
			}
			if !ok || secret != want || rejected {
				w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
				w.WriteHeader(401)
				return
			}
			backend.ServeHTTP(w, r)
		}))
		defer host.Close()
		mainURL, childURL := host.URL+"/App.git", host.URL+"/Lib.git"
		run("init", "-b", "main", "Lib.git")
		run("-C", "Lib.git", "config", "uploadpack.allowReachableSHA1InWant", "true")
		save := func(path, contents string) {
			t.Helper()
			if e := os.WriteFile(filepath.Join(dir, path), []byte(contents), 0600); e != nil {
				t.Fatal(e)
			}
		}
		save("Lib.git/lib.txt", "PINNED")
		run("-C", "Lib.git", "add", "lib.txt")
		run("-C", "Lib.git", "commit", "-m", "approved")
		pin := run("-C", "Lib.git", "rev-parse", "HEAD")
		save("Lib.git/lib.txt", "NOT-APPROVED")
		run("-C", "Lib.git", "commit", "-am", "later")
		run("init", "-b", "main", "App.git")
		run("-C", "App.git", "update-index", "--add", "--cacheinfo", "160000,"+pin+",libs/dependency")
		setModules := func(url string) {
			t.Helper()
			save("App.git/.gitmodules", "[submodule \"library\"]\n\tpath = libs/dependency\n\turl = "+url+"\n")
			run("-C", "App.git", "add", ".gitmodules")
			run("-C", "App.git", "commit", "-m", "link")
		}
		setModules(host.URL + "/unauthorized.git")
		p := newPilotGraph(t, driver, location)
		p.worker(t)
		app, key := p.privateRepo(t, "App", mainURL, parentSecret)
		child, childKey := p.privateRepo(t, "Lib", childURL, childSecret)
		source := object{"id": "main", "repositoryId": app, "ref": object{"kind": "BRANCH", "value": "main"}}
		pilotCheckout(p, source, `test ! -e App/libs/dependency/lib.txt`)
		p.run(t, "SUCCESS")
		module := object{"path": "libs/dependency", "repositoryId": child}
		source["submodules"] = []any{module}
		preview := func(code int) object {
			t.Helper()
			p.publish(t)
			v := p.post(t, "flows/start/preview", object{"version": 1}, code)
			if encoded := encode(v); strings.Contains(encoded, parentSecret) || strings.Contains(encoded, childSecret) || strings.Contains(encoded, childKey) {
				t.Fatal("credential in preview")
			}
			return v
		}
		preview(400)
		setModules(childURL)
		for _, bad := range []string{"../unsafe", ".git/config", "a//b", "libs/other", "x/../z"} {
			module["path"] = bad
			preview(400)
		}
		module["path"] = "libs/dependency"
		module["repositoryId"] = uuid.NewString()
		preview(400)
		module["repositoryId"] = child
		p.put(t, "update repositories set credential_id=? where id=?", key, child)
		preview(400)
		p.put(t, "update repositories set credential_id=? where id=?", childKey, child)
		if childRequests.Load() != 0 || otherRequests.Load() != 0 {
			t.Fatal("accessed a child before verifying its registration")
		}
		denied.Store(true)
		preview(400)
		denied.Store(false)
		if childRequests.Load() == 0 {
			t.Fatal("did not verify child access")
		}
		pilotCheckout(p, source, `test "$(git -C App/libs/dependency rev-parse HEAD)" = `+pin+` && test "$(cat App/libs/dependency/lib.txt)" = PINNED`)
		plan := preview(201)
		if !strings.Contains(encode(plan), pin) {
			t.Fatal(plan)
		}
		detail := p.run(t, "SUCCESS")
		if !strings.Contains(encode(detail), pin) || strings.Contains(encode(detail), childKey) || otherRequests.Load() != 0 {
			t.Fatal("child pin or grant in run detail")
		}
		if w := p.call(t, "DELETE", "projects/"+p.project+"/repositories/"+child, nil, nil); w.Code != 409 {
			t.Fatalf("archived a published submodule: %d %s", w.Code, w.Body.String())
		}
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "WEBHOOK")
		p.post(t, "triggers", object{"kind": "WEBHOOK", "name": "gitlink", "webhookProtocol": "GITEA", "enabled": true, "flowId": "start", "sourceId": "main"}, 201)
		p.put(t, "update credentials set status='DISABLED' where id=?", childKey)
		preview(400)
	})
}
