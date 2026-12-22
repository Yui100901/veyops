package control

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/google/uuid"
)

// Real manual starts and a fresh runner per advancement, so neither the
// host FIFO nor the entry queue can rely on in-process state.
func TestEntryScheduling(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		f.base = "projects/" + f.project + "/execution-graph/flows/start/"
		nodes := items(at(items(f.def["flows"])[0], "nodes"))
		nodes[1] = object{"id": "log", "name": "Work", "type": "DELAY", "delaySeconds": 3600}
		for _, mode := range []string{"PARALLEL", "FIFO", "LATEST", "CANCEL_SAFE"} {
			t.Run(mode, func(t *testing.T) {
				obj(at(nodes[0], "start"))["scheduling"] = object{"mode": mode, "scope": "FLOW"}
				f.put(t, "update execution_graph_versions set definition_json=?", encode(f.def))
				f.put(t, "update execution_graphs set draft_json=?", encode(f.def))
				start := func() string {
					t.Helper()
					p := f.post(t, "preview", object{"version": 1}, 201)
					b := object{"version": 1, "idempotencyKey": uuid.NewString(), "expectedConfigurationHash": p["configurationHash"]}
					id := field(f.post(t, "run", b, 201), "id")
					if id == "" || field(f.post(t, "run", b, 201), "id") != id {
						t.Fatal("non-idempotent start")
					}
					return id
				}
				advance := func(id string) {
					t.Helper()
					if err := graphadvance.New(f.q.api.Database).Advance(t.Context(), id); err != nil {
						t.Fatal(err)
					}
				}
				done := func(id string) {
					t.Helper()
					f.put(t, "update execution_node_runs set started_at=1 where run_id=? and node_type='DELAY' and status='WAITING'", id)
					advance(id)
				}
				expect := func(id, status string) {
					t.Helper()
					var got string
					if err := f.q.row("select status from execution_flow_runs where id=?", id).Scan(&got); err != nil || got != status {
						t.Fatalf("run %s: %s, want %s (%v)", id, got, status, err)
					}
				}
				a, b, c := start(), start(), start()
				advance(c)
				switch mode {
				case "PARALLEL":
					expect(a, "WAITING")
					expect(b, "WAITING")
					expect(c, "WAITING")
					done(c)
					done(b)
					done(a)
				case "FIFO":
					expect(a, "WAITING")
					expect(b, "QUEUED")
					expect(c, "QUEUED")
					done(a)
					advance(c)
					expect(c, "QUEUED")
					advance(b)
					expect(b, "WAITING")
					done(b)
					advance(c)
					expect(c, "WAITING")
					done(c)
				case "LATEST", "CANCEL_SAFE":
					expect(c, "QUEUED")
					expect(b, "CANCEL_REQUESTED")
					advance(b)
					expect(b, "CANCELLED")
					view, err := f.q.graphRunDetail(f.project, b)
					if err != nil || at(view, "schedule", "replacement") == nil {
						t.Fatal("missing replacement receipt", err, view["schedule"])
					}
					if mode == "LATEST" {
						expect(a, "WAITING")
						done(a)
					} else {
						expect(a, "CANCEL_REQUESTED")
						advance(a)
						expect(a, "CANCELLED")
					}
					advance(c)
					expect(c, "WAITING")
					done(c)
				}
				expect(c, "SUCCESS")
				f.count(t, "system_settings where key like 'entry-group:%' or key like 'entry-wait:%'", 0)
			})
		}
	})
}

func TestHistoricalPush(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "WEBHOOK")
		f.q.api.GraphRunner = graphadvance.New(f.q.api.Database)
		password := uuid.NewString()
		port, fp := graphCheckoutHost(t, t.TempDir(), password)
		ssh, err := f.q.api.Vault.Seal(map[string]string{"password": password})
		if err != nil {
			t.Fatal(err)
		}
		f.put(t, "update credentials set ciphertext=?,nonce=?,auth_tag=? where name='test'", ssh.Ciphertext, ssh.Nonce, ssh.Tag)
		f.put(t, "update servers set username='deploy',port=?,host_key_fingerprint=?,automatic_execution_credential_nonce=?", port, fp, ssh.Nonce)
		git, first, advance := graphGitRemote(t)
		head := advance()
		cred, err := f.q.api.Vault.Seal(map[string]string{"username": "git", "password": "fixture-git-first"})
		if err != nil {
			t.Fatal(err)
		}
		id, repo, url := uuid.NewString(), uuid.NewString(), git+"/team/App.git"
		f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'app','GIT_TOKEN',?,?,?,'u',0,0)", id, cred.Ciphertext, cred.Nonce, cred.Tag)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,credential_id,default_branch,created_at,updated_at) values(?,?,'app',?,?,'main',0,0)", repo, f.project, url, id)
		nodes := items(at(items(f.def["flows"])[0], "nodes"))
		start := obj(at(nodes[0], "start"))
		start["sources"] = []any{object{"id": "watched", "repositoryId": repo, "ref": object{"kind": "BRANCH", "value": "main"}}}
		start["scheduling"] = object{"mode": "LATEST", "scope": "REF_TARGET", "pushes": "EACH"}
		nodes[1] = object{"id": "log", "type": "CHECKOUT", "name": "Git"}
		f.put(t, "update execution_graph_versions set definition_json=?", encode(f.def))
		f.put(t, "update execution_graphs set draft_json=?", encode(f.def))
		rule := f.post(t, "", object{"name": "all", "kind": "WEBHOOK", "webhookProtocol": "GITEA", "flowId": "start", "enabled": true}, 201)
		send := func(key, sha string, status int, code string) object {
			t.Helper()
			b := object{"ref": "refs/heads/main", "after": sha, "repository": object{"clone_url": url, "full_name": "team/App"}}
			mac := hmac.New(sha256.New, []byte(field(rule, "secret")))
			mac.Write([]byte(encode(b)))
			headers := map[string]string{"X-Gitea-Event": "push", "X-Gitea-Signature": fmt.Sprintf("%x", mac.Sum(nil)), "X-Gitea-Delivery": key}
			receipt := webhookResponse(t, f.call(t, "POST", "graph-webhooks/"+field(rule, "id"), b, headers), status)
			if receipt["code"] != code || receipt["deliveryId"] != key {
				t.Fatalf("unexpected %s receipt: %v", key, receipt)
			}
			return receipt
		}
		latest := send("head", head, 202, "ACCEPTED")
		late := send("late", first, 202, "ACCEPTED")
		if late["status"] != "QUEUED" || latest["status"] != "QUEUED" || late["runId"] == latest["runId"] {
			t.Fatal(latest, late)
		}
		replay := send("late", first, 200, "DUPLICATE")
		repeat := send("repeat", first, 200, "DUPLICATE")
		if replay["runId"] != late["runId"] || replay["replayed"] != true || repeat["status"] != "IGNORED" || repeat["duplicateOf"] != late["id"] || repeat["runId"] != late["runId"] {
			t.Fatal("duplicate push accepted")
		}
		if send("unreachable", strings.Repeat("1", 40), 422, "POLICY_REJECTED")["status"] != "REJECTED" {
			t.Fatal("unexpected commit accepted")
		}
		f.count(t, "execution_flow_runs", 2)
		f.count(t, "execution_graph_source_observations where commit_sha=?", 1, head)
		var raw string
		if err = f.q.row("select inputs_json from execution_flow_runs where id=?", late["runId"]).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		snapshot, err := parseObject(raw)
		if err != nil || at(items(at(snapshot, "simplified", "sources"))[0], "source", "commitSha") != first || snapshot["sourceOrder"] != float64(0) {
			t.Fatal("late push did not freeze the verified ancestor")
		}
	})
}

func TestEntryIsolation(t *testing.T) {
	for _, scope := range []string{"FLOW", "REF", "TARGET", "REF_TARGET"} {
		group := entryGroup("p", "f", scope, "main", "app")
		if (group == entryGroup("p", "f", scope, "dev", "app")) == strings.Contains(scope, "REF") ||
			(group == entryGroup("p", "f", scope, "main", "other")) == strings.Contains(scope, "TARGET") ||
			group == entryGroup("p", "f2", scope, "main", "app") || group == entryGroup("another", "f", scope, "main", "app") {
			t.Fatal(scope)
		}
	}
}

func TestEntryCannotInterruptRelease(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		f.q.api.GraphRunner = graphadvance.New(f.q.api.Database)
		f.base = "projects/" + f.project + "/execution-graph/flows/start/"
		nodes := items(at(items(f.def["flows"])[0], "nodes"))
		start := obj(at(nodes[0], "start"))
		start["scheduling"] = object{"mode": "CANCEL_SAFE"}
		start["deployment"] = object{"scope": "service"}
		nodes[1] = object{"id": "log", "name": "deploy", "type": "SHELL", "shell": object{"command": "true"}}
		f.put(t, "update execution_graph_versions set definition_json=?", encode(f.def))
		f.put(t, "update execution_graphs set draft_json=?", encode(f.def))
		submit := func() string {
			t.Helper()
			p := f.post(t, "preview", object{"version": 1}, 201)
			return field(f.post(t, "run", object{"version": 1, "idempotencyKey": uuid.NewString(), "expectedConfigurationHash": p["configurationHash"]}, 201), "id")
		}
		a, b := submit(), submit()
		f.count(t, "execution_flow_runs where id=? and status='RUNNING'", 1, a)
		f.count(t, "execution_flow_runs where id=? and status='QUEUED' and execution_admitted_at is null", 1, b)
		f.count(t, "execution_node_runs where task_id is not null", 1)
		f.count(t, "audit_logs where action='execution-flow.replace'", 0)
		f.count(t, "audit_logs where action='execution-flow.wait' and resource_id=?", 1, b)
	})
}
