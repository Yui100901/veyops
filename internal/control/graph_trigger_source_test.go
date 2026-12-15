package control

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/google/uuid"
)

func TestNativeTriggerSources(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("target Git script requires a POSIX shell")
	}
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "API,WEBHOOK,CRON,UPSTREAM")
		f.q.api.GraphRunner = graphadvance.New(f.q.api.Database)
		password := uuid.NewString()
		port, fingerprint := graphCheckoutHost(t, t.TempDir(), password)
		ssh, err := f.q.api.Vault.Seal(map[string]string{"password": password})
		if err != nil {
			t.Fatal(err)
		}
		f.put(t, "update credentials set ciphertext=?,nonce=?,auth_tag=? where name='test'", ssh.Ciphertext, ssh.Nonce, ssh.Tag)
		f.put(t, "update servers set username='deploy',port=?,host_key_fingerprint=?,automatic_execution_credential_nonce=?", port, fingerprint, ssh.Nonce)

		a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
		var head atomic.Value
		head.Store(a)
		var block atomic.Bool
		entered := make(chan struct{}, 1)
		git := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/team/App.git/info/refs" || r.URL.Query().Get("service") != "git-upload-pack" {
				http.NotFound(w, r)
				return
			}
			if block.Load() {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				return
			}
			sha := head.Load().(string)
			if sha == "" {
				w.WriteHeader(503)
				return
			}
			packet := func(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			fmt.Fprint(w, packet("# service=git-upload-pack\n"), "0000", packet(sha+" HEAD\x00symref=HEAD:refs/heads/main\n"), packet(sha+" refs/heads/main\n"),
				packet(strings.Repeat("c", 40)+" refs/tags/v1.2.3\n"), packet(b+" refs/tags/v1.2.3^{}\n"),
				packet(b+" refs/tags/v1.2.4\n"), packet(a+" refs/tags/build-7\n"), "0000")
		}))
		defer git.Close()
		repo, clone := uuid.NewString(), git.URL+"/team/App.git"
		f.put(t, "insert into repositories(id,project_id,name,clone_url,default_branch,created_at,updated_at) values(?,?,'App',?,'main',0,0)", repo, f.project, clone)
		nodes := items(at(obj(items(f.def["flows"])[0]), "nodes"))
		obj(at(nodes[0], "start"))["sources"] = []any{object{"id": "watched", "repositoryId": repo, "ref": object{"kind": "BRANCH", "value": "main"}}}
		nodes[1] = object{"id": "log", "type": "CHECKOUT", "name": "Git"}
		f.put(t, "update execution_graph_versions set definition_json=?", encode(f.def))
		f.put(t, "update execution_graphs set draft_json=?", encode(f.def))
		create := func(protocol string) object {
			return f.post(t, "", object{"name": protocol, "kind": "WEBHOOK", "webhookProtocol": protocol, "flowId": "start", "enabled": true}, 201)
		}
		const ref = "refs/heads/main"
		gitea, bearer, signed := create("GITEA"), create("BEARER"), create("SIGNED")
		if signed["sourceId"] != "watched" {
			t.Fatal(signed)
		}
		poll := f.post(t, "", object{"name": "changes", "kind": "CRON", "cron": "* * * * *", "flowId": "start", "enabled": true, "cronMode": "POLL", "timeZone": "UTC"}, 201)
		post := func(hook, body object, headers map[string]string, test bool, status int) object {
			t.Helper()
			path := "graph-webhooks/" + field(hook, "id")
			if test {
				path += "/test"
			}
			return ruleResponse(t, f.call(t, "POST", path, body, headers), status)
		}
		send := func(key, sha, url, branch, secret string, test bool, want int) object {
			t.Helper()
			body := object{"ref": branch, "after": sha, "repository": object{"clone_url": url, "full_name": "team/App"}, "commits": []any{object{"message": "do-not-store-" + strings.Repeat("a", 140000)}}}
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write([]byte(encode(body)))
			return post(gitea, body, map[string]string{"X-Gitea-Event": "push", "X-Gitea-Signature": fmt.Sprintf("%x", mac.Sum(nil)), "X-Gitea-Delivery": key}, test, want)
		}
		secret := field(gitea, "secret")
		send("noauth", a, clone, ref, "wrong", false, 401)
		f.count(t, "execution_graph_trigger_events", 0)
		for key, out := range map[string]object{
			"ref":     send("ref", a, clone, "refs/heads/other", secret, false, 202),
			"repo":    send("repo", a, clone+"x", ref, secret, false, 202),
			"deleted": send("deleted", strings.Repeat("0", 40), clone, ref, secret, false, 202),
			"stale":   send("stale", b, clone, ref, secret, false, 202),
		} {
			if out["status"] != "IGNORED" {
				t.Fatal(key, out)
			}
		}
		if out := send("test", a, clone, ref, secret, true, 202); out["status"] != "TESTED" || out["runId"] != nil {
			t.Fatal(out)
		}
		f.count(t, "execution_graph_source_observations", 0)
		f.count(t, "execution_flow_runs", 0)

		tick := func() {
			t.Helper()
			// Both independent scanners see the same slot. The first observer
			// establishes a baseline or enqueues exactly one change.
			stamp := now()
			f.put(t, "update execution_graph_triggers set next_at=? where id=?", stamp-1, poll["id"])
			var wg sync.WaitGroup
			for range 2 {
				wg.Go(func() {
					if err := f.q.api.GraphTriggerSweep()(t.Context(), stamp); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
		}
		tick()
		tick()
		f.count(t, "execution_graph_trigger_events where trigger_id=?", 0, poll["id"])
		f.count(t, "execution_graph_source_observations where sequence=1 and commit_sha=? and event_id is null", 1, a)
		head.Store("")
		tick()
		f.count(t, "execution_graph_trigger_events where trigger_id=? and status='REJECTED'", 1, poll["id"])
		f.count(t, "execution_graph_source_observations where sequence=1 and commit_sha=?", 1, a)
		head.Store(b)
		tick()
		f.count(t, "execution_flow_runs where trigger_type='CRON'", 1)
		f.count(t, "execution_graph_source_observations where sequence=2 and commit_sha=? and event_id is not null", 1, b)
		f.count(t, "execution_graph_trigger_events where trigger_id=? and status='QUEUED' and input_value like ?", 1, poll["id"], "%previousCommitSha%"+a+"%")
		f.count(t, "execution_flow_runs where inputs_json like ? and inputs_json like ?", 1, "%eventPinned%true%", "%"+b+"%")
		duplicate := send("already", b, clone, ref, secret, false, 202)
		if duplicate["status"] != "IGNORED" || duplicate["duplicateOf"] == nil || duplicate["runId"] == nil {
			t.Fatal(duplicate)
		}
		history := f.call(t, "GET", f.base+"/"+field(gitea, "id")+"/events", nil, nil)
		if history.Code != 200 || !strings.Contains(history.Body.String(), field(duplicate, "duplicateOf")) || strings.Contains(history.Body.String(), "do-not-store") {
			t.Fatal(history.Code, history.Body.String())
		}
		head.Store(a)
		pushed := send("rollback", a, clone, ref, secret, false, 202)
		if pushed["status"] != "QUEUED" || at(pushed, "metadata", "sourceId") != "watched" {
			t.Fatal(pushed)
		}
		head.Store("")
		if replay := send("rollback", a, clone, ref, secret, false, 202); replay["id"] != pushed["id"] {
			t.Fatal(replay)
		}
		send("rollback", b, clone, ref, secret, false, 409)
		head.Store(a)
		tick()
		f.count(t, "execution_flow_runs", 2)
		f.count(t, "execution_graph_source_observations where sequence=3 and commit_sha=?", 1, a)

		rotated := f.post(t, "/"+field(bearer, "id")+"/rotate-secret", object{}, 201)
		token := func(secret, sha string, status int) object {
			return post(bearer, object{"eventId": "bearer", "ref": ref, "commitSha": sha}, map[string]string{"Authorization": "Bearer " + secret}, false, status)
		}
		token(field(bearer, "secret"), b, 401)
		token(field(rotated, "secret"), "bad", 400)
		head.Store(b)
		if out := token(field(rotated, "secret"), b, 202); out["status"] != "QUEUED" {
			t.Fatal(out)
		}
		head.Store(a)
		payload := object{"repositoryId": repo, "ref": ref, "commitSha": a}
		if out := post(signed, payload, signedHook("source", field(signed, "secret"), payload, now()/1000), false, 202); out["status"] != "QUEUED" {
			t.Fatal(out)
		}
		f.count(t, "execution_flow_runs", 4)
		f.count(t, "execution_graph_source_observations where sequence=5 and commit_sha=?", 1, a)

		checkTagDeliveries(t, f, clone, repo, a, b, post)
		// A cancelled remote poll leaves the slot due, releases all resources
		// and never prevents unrelated database writes during the HTTP request.
		block.Store(true)
		due := now() - 1
		f.put(t, "update execution_graph_triggers set next_at=? where id=?", due, poll["id"])
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- f.q.api.GraphTriggerSweep()(ctx, now()) }()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("poll did not reach Git")
		}
		f.put(t, "update projects set updated_at=updated_at where id=?", f.project)
		cancel()
		if err := <-done; err == nil {
			t.Fatal("cancelled poll succeeded")
		}
		f.count(t, "execution_graph_triggers where id=? and next_at=?", 1, poll["id"], due)
	})
}

func TestTriggerArtifactParameters(t *testing.T) {
	id := uuid.NewString()
	flow := object{"nodes": []any{object{"type": "START", "start": object{"artifacts": []any{
		object{"source": "RUN_PARAMETER", "artifactDefinitionId": uuid.NewString(), "key": "SITE"},
		object{"source": "FIXED", "artifactDefinitionId": uuid.NewString(), "key": "PINNED"},
	}}}}}
	good := object{"source": "VALUE", "value": id}
	params, err := triggerArtifactParameters(flow, object{"artifact:SITE": good})
	if err != nil || params["artifact:SITE"] != id {
		t.Fatal(params, err)
	}
	for _, bad := range []object{
		{"artifact:PINNED": good}, {"artifact:missing": good},
		{"artifact:SITE": object{"source": "EVENT", "field": "ref"}},
		{"artifact:SITE": object{"source": "VALUE", "value": "bad"}},
	} {
		if _, err := triggerArtifactParameters(flow, bad); err == nil {
			t.Fatal("unsafe mapping", bad)
		}
	}
}
