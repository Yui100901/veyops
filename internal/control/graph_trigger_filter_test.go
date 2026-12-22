package control

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/google/uuid"
)

func TestGiteaPushFilters(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Git HTTP and POSIX SSH fixture")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git is required")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.test", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.test")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-b", "main", "team/App.git")
	run("-C", "team/App.git", "commit", "--allow-empty", "-m", "base")
	base := run("-C", "team/App.git", "rev-parse", "HEAD")
	run("-C", "team/App.git", "switch", "-c", "release/stable")
	for _, name := range []string{"web/index", "api/app", "api/docs/readme"} {
		p := filepath.Join(dir, "team/App.git", name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run("-C", "team/App.git", "add", ".")
	run("-C", "team/App.git", "commit", "-m", "add services")
	middle := run("-C", "team/App.git", "rev-parse", "HEAD")
	run("-C", "team/App.git", "mv", "api/app", "web/app")
	run("-C", "team/App.git", "commit", "-m", "move")
	last := run("-C", "team/App.git", "rev-parse", "HEAD")
	run("-C", "team/App.git", "commit", "--allow-empty", "-m", "empty")
	head := run("-C", "team/App.git", "rev-parse", "HEAD")
	host := httptest.NewServer(&cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}})
	defer host.Close()
	clone := host.URL + "/team/App.git"

	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "WEBHOOK")
		f.q.api.GraphRunner = graphadvance.New(f.q.api.Database)
		password := uuid.NewString()
		port, fingerprint := graphCheckoutHost(t, t.TempDir(), password)
		ssh, err := f.q.api.Vault.Seal(map[string]string{"password": password})
		if err != nil {
			t.Fatal(err)
		}
		f.put(t, "update credentials set ciphertext=?,nonce=?,auth_tag=? where name='test'", ssh.Ciphertext, ssh.Nonce, ssh.Tag)
		f.put(t, "update servers set username='deploy',port=?,host_key_fingerprint=?,automatic_execution_credential_nonce=?", port, fingerprint, ssh.Nonce)
		repo := uuid.NewString()
		f.put(t, "insert into repositories(id,project_id,name,clone_url,default_branch,created_at,updated_at) values(?,?,'App',?,'main',0,0)", repo, f.project, clone)
		nodes := items(at(obj(items(f.def["flows"])[0]), "nodes"))
		obj(at(nodes[0], "start"))["sources"] = []any{object{"id": "watched", "repositoryId": repo, "ref": object{"kind": "BRANCH", "value": "main"}}}
		nodes[1] = object{"id": "log", "type": "CHECKOUT", "name": "Git"}
		f.put(t, "update execution_graph_versions set definition_json=?", encode(f.def))
		f.put(t, "update execution_graphs set draft_json=?", encode(f.def))
		rule := object{"kind": "WEBHOOK", "flowId": "start", "name": "service", "enabled": true, "webhookProtocol": "GITEA", "sourceId": "watched"}
		for _, bad := range []object{{}, {"extra": 1}, {"branches": []string{"*"}}, {"excludeBranches": []string{"main"}}, {"branches": []string{"refs/heads/x"}}, {"branches": []string{"a", "a"}}, {"paths": []string{"../top"}}, {"paths": []string{"a//b"}}, {"paths": []string{"**"}}, {"paths": []string{"*.go"}}, {"paths": "api"}} {
			rule["pushFilter"] = bad
			f.post(t, "", rule, 400)
		}
		filter := object{"branches": []string{"main", "release/*"}, "excludeBranches": []string{"release/draft"}, "paths": []string{"api/**"}, "excludePaths": []string{"api/docs/**"}}
		rule["pushFilter"] = filter
		for k, v := range (object{"tagPattern": "*", "ref": "refs/heads/main", "webhookProtocol": "BEARER", "refPrefix": "refs/heads/"}) {
			rule[k] = v
			f.post(t, "", rule, 400)
			delete(rule, k)
			rule["webhookProtocol"] = "GITEA"
		}
		hook := f.post(t, "", rule, 201)
		if at(hook, "pushFilter", "branches") == nil {
			t.Fatal(hook)
		}
		send := func(key, branch, before, after string, want int) object {
			t.Helper()
			body := object{"ref": "refs/heads/" + branch, "before": before, "after": after, "repository": object{"clone_url": clone, "full_name": "team/App"}, "total_commits": 8, "commits": []any{object{"added": []string{"do-not-store"}}}}
			mac := hmac.New(sha256.New, []byte(field(hook, "secret")))
			mac.Write([]byte(encode(body)))
			w := f.call(t, "POST", "graph-webhooks/"+field(hook, "id"), body, map[string]string{"X-Gitea-Event": "push", "X-Gitea-Signature": fmt.Sprintf("%x", mac.Sum(nil)), "X-Gitea-Delivery": key})
			var response struct{ Data, Error object }
			if w.Code != want || json.Unmarshal(w.Body.Bytes(), &response) != nil || strings.Contains(w.Body.String(), "do-not-store") {
				t.Fatalf("got %d want %d %s", w.Code, want, w.Body)
			}
			if want >= 400 {
				return response.Error
			}
			return response.Data
		}
		const branch = "release/stable"
		zero := strings.Repeat("0", 40)
		send("excluded", "release/draft", base, head, 200)
		send("outside", "feature/demo", base, head, 200)
		send("deleted", branch, head, zero, 200)
		send("late", branch, base, middle, 200)
		for _, before := range []string{"", strings.Repeat("b", 40)} {
			if got := send(uuid.NewString(), branch, before, head, 422); got["code"] != "RANGE_UNVERIFIED" {
				t.Fatal(got)
			}
		}
		for key, before := range map[string]string{"empty": last, "created": zero} {
			if got := send(key, branch, before, head, 200); at(got, "metadata", "pathMatched") != false {
				t.Fatal(got)
			}
		}
		f.count(t, "execution_graph_source_observations", 0)
		f.count(t, "execution_flow_runs", 0)
		res := send("rename", branch, middle, head, 202)
		if at(res, "metadata", "pathMatched") != true || at(res, "metadata", "changedPathCount") != float64(2) {
			t.Fatal(res)
		}
		if dupe := send("rename", branch, middle, head, 200); dupe["code"] != "DUPLICATE" {
			t.Fatal(dupe)
		}
		send("rename", branch, base, head, 409)
		if dupe := send("all", branch, base, head, 200); dupe["code"] != "DUPLICATE" || at(dupe, "metadata", "changedPathCount") != float64(4) {
			t.Fatal(dupe)
		}
		f.count(t, "execution_flow_runs where inputs_json like ? and inputs_json like ? and inputs_json like ?", 1, "%eventPinned%true%", "%refs/heads/release/stable%", "%"+head+"%")
		f.count(t, "execution_graph_trigger_events where input_value like ?", 0, "%do-not-store%")
	})
}
