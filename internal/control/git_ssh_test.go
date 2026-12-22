package control

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func pilotCheckout(p *pilotGraph, source object, command string) {
	nodes := items(p.flow["nodes"])
	obj(at(nodes[0], "start"))["sources"] = []any{source}
	p.flow["nodes"] = []any{nodes[0], object{"id": "log", "name": "Git", "type": "CHECKOUT"}, object{"id": "check", "name": "Verify", "type": "CHECK", "shell": object{"command": command}}, nodes[len(nodes)-1]}
	p.flow["edges"] = []any{object{"from": "start", "to": "log"}, object{"from": "log", "to": "check"}, object{"from": "check", "to": "end"}}
}

func TestGitSSH(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux target required")
	}
	for _, tool := range []string{"git", "ssh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " required")
		}
	}
	host, _ := fixtureKey(t)
	deploy, private := fixtureKey(t)
	other, _ := fixtureKey(t)
	dir := t.TempDir()
	git := fixtureGit(t, dir)
	git("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "version"), []byte("first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "version")
	git("commit", "-m", "first")
	sha := git("rev-parse", "HEAD")
	git("tag", "-a", "v1", "-m", "tag")
	clone := fixtureGitSSH(t, host, deploy, dir)
	const alias = "https://forge.example.test/team/App.git"

	controlDatabases(t, func(t *testing.T, driver, location string) {
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "WEBHOOK")
		p := newPilotGraph(t, driver, location)
		p.worker(t)
		repos := "projects/" + p.project + "/repositories"
		secret := object{"privateKey": private, "sshUrl": clone, "hostKey": string(ssh.MarshalAuthorizedKey(host.PublicKey())), "serverIds": p.server}
		call := func(method, path string, in object, code int) object {
			t.Helper()
			w := p.call(t, method, path, in, nil)
			if strings.Contains(w.Body.String(), "PRIVATE KEY") || strings.Contains(w.Body.String(), secret["hostKey"].(string)[:28]) {
				t.Fatal("credential material in API")
			}
			return ruleResponse(t, w, code)
		}
		create := func(kind string, data object, status int) object {
			t.Helper()
			return call("POST", "credentials", object{"name": uuid.NewString(), "type": kind, "secret": data}, status)
		}
		for _, bad := range []string{"git@host:../repo.git", "ssh://bob@host/a/r", "git@host:team/App.git -v", "ssh://git@host:22/team/x?query", "ssh://git@host/team/%2f.git"} {
			secret["sshUrl"] = bad
			create("GIT_SSH_KEY", secret, 400)
		}
		secret["sshUrl"] = clone
		secret["hookUrl"] = "https://forge.example.test/team/not-App.git"
		create("GIT_SSH_KEY", secret, 400)
		delete(secret, "hookUrl")
		key := field(create("GIT_SSH_KEY", secret, 201), "id")
		create("SSH_KEY", object{"privateKey": private}, 400)
		login := field(create("SSH_KEY", object{"privateKey": "legacy"}, 201), "id")
		call("POST", repos, object{"name": "Bad", "cloneUrl": clone, "credentialId": login}, 400)
		call("POST", repos, object{"name": "Bad", "cloneUrl": clone + "v2", "credentialId": key}, 400)
		call("POST", repos, object{"name": "Bad", "cloneUrl": alias, "credentialId": key}, 400)
		r := call("POST", repos, object{"name": "App", "provider": "GITEA", "cloneUrl": clone, "credentialId": key}, 201)
		if r["defaultBranch"] != "main" || r["branchSyncStatus"] != "CURRENT" || !strings.Contains(encode(r["tagNames"]), "v1") {
			t.Fatal(r)
		}
		id := field(r, "id")
		path := repos + "/" + id
		call("GET", path+"/connection", nil, 200)
		if history := call("GET", path+"/commits", nil, 200); !strings.Contains(encode(history), sha) {
			t.Fatal(history)
		}
		call("POST", "credentials/"+key+"/usage/check", object{"kind": "repo", "target": id}, 201)
		source := object{"id": "watched", "repositoryId": id, "ref": object{"kind": "BRANCH", "value": "main"}}
		pilotCheckout(p, source, `test "$(git -C App rev-parse HEAD)" = `+sha+` && test "$(cat App/version)" = first && test -z "$SSH_AUTH_SOCK" && ! test -e "$HOME/.ssh/id_ed25519"`)
		p.publish(t)
		rule := object{"name": "ssh", "kind": "WEBHOOK", "webhookProtocol": "GITEA", "flowId": "start", "enabled": true, "sourceId": "watched"}
		p.post(t, "triggers", rule, 400)
		rotate := func() { t.Helper(); call("PATCH", "credentials/"+key, object{"secret": secret}, 200) }
		secret["hookUrl"] = alias
		secret["hostKey"] = string(ssh.MarshalAuthorizedKey(other.PublicKey()))
		rotate()
		call("GET", path+"/connection", nil, 502)
		p.post(t, "flows/start/preview", object{"version": 1}, 400)
		secret["hostKey"] = string(ssh.MarshalAuthorizedKey(host.PublicKey()))
		second := uuid.NewString()
		p.host(t, second)
		secret["serverIds"] = second
		rotate()
		p.post(t, "flows/start/preview", object{"version": 1}, 403)
		secret["serverIds"] = p.server
		rotate()
		t.Run("target without ssh client", func(t *testing.T) {
			bin := t.TempDir()
			for _, name := range []string{"timeout", "sh", "git", "awk", "mktemp", "rm"} {
				file, err := exec.LookPath(name)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink(file, filepath.Join(bin, name)); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin)
			w := p.call(t, "POST", p.base+"flows/start/preview", object{"version": 1}, nil)
			if w.Code != 400 || !strings.Contains(w.Body.String(), "OpenSSH") || strings.Contains(w.Body.String(), "PRIVATE KEY") {
				t.Fatal(w.Code, w.Body.String())
			}
		})
		preview := p.post(t, "flows/start/preview", object{"version": 1}, 201)
		if !strings.Contains(encode(preview), sha) {
			t.Fatal(preview)
		}
		p.run(t, "SUCCESS")
		hook := p.post(t, "triggers", rule, 201)
		deliver := func(url string, status int) object {
			t.Helper()
			body := object{"ref": "refs/heads/main", "after": sha, "repository": object{"clone_url": url, "full_name": "team/App"}}
			mac := hmac.New(sha256.New, []byte(field(hook, "secret")))
			mac.Write([]byte(encode(body)))
			w := p.call(t, "POST", "graph-webhooks/"+field(hook, "id"), body, map[string]string{"X-Gitea-Signature": fmt.Sprintf("%x", mac.Sum(nil)), "X-Gitea-Delivery": uuid.NewString(), "X-Gitea-Event": "push"})
			return ruleResponse(t, w, status)
		}
		if v := deliver("https://other.example.test/team/App.git", 200); v["code"] != "IGNORED" {
			t.Fatal(v)
		}
		run := deliver(alias, 202)
		p.wait(t, run, "SUCCESS")
		rotate()
		deliver(alias, 409)
		for _, fileRoot := range []string{p.homes[p.server], p.logs} {
			if err := filepath.WalkDir(fileRoot, func(name string, e os.DirEntry, err error) error {
				if err != nil || !e.Type().IsRegular() {
					return err
				}
				raw, err := os.ReadFile(name)
				if strings.Contains(string(raw), "BEGIN OPENSSH PRIVATE KEY") {
					t.Error("private key reached target or task log")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
	})
}
