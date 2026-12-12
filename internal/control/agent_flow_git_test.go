package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

// A live branch can move without any publication, server, repository or
// conversation row changing. Use the same local SSH and Git HTTP servers as
// ordinary control runs and inspect only the durable queue, never a model.
func TestAgentFlowGitDrift(t *testing.T) {
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, func(t *testing.T, driver, location string) {
		url, first, advance := graphGitRemote(t)
		password := uuid.NewString()
		port, fingerprint := graphCheckoutHost(t, t.TempDir(), password)
		f := setupChat(t, driver, location)
		q := f.q
		q.token = f.token
		q.api.GraphRunner = q.api.graphRunner()
		f.post(t, "providers", object{"name": "provider", "model": "fixture", "baseUrl": "https://example.test/v1", "apiKey": "agent-key-test", "enabled": true, "timeoutSeconds": 10}, 201)
		project, server, repo := uuid.NewString(), uuid.NewString(), uuid.NewString()
		credential := func(kind, user, pass string) string {
			t.Helper()
			env, err := q.api.Vault.Seal(map[string]string{"username": user, "password": pass})
			if err != nil {
				t.Fatal(err)
			}
			id := uuid.NewString()
			f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,?,?,?,?,?,'u',0,0)", id, id, kind, env.Ciphertext, env.Nonce, env.Tag)
			return id
		}
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'app','agent-git','u',1,1)", project)
		f.put(t, "insert into servers(id,name,host,port,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'git-host','127.0.0.1',?,'deploy',?,?,0,0)", server, port, credential("SSH_PASSWORD", "deploy", password), fingerprint)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,credential_id,created_at,updated_at) values(?,?,'app',?,?,0,0)", repo, project, url+"/App.git", credential("GIT_TOKEN", "git", "fixture-git-first"))
		cfg := object{"execution": object{"serverId": server}, "sources": []any{object{"id": "a", "repositoryId": repo}}, "environmentEntries": []any{object{"kind": "FILE", "sourceId": "a", "path": "./.env"}}}
		flow := object{"id": "start", "name": "checkout", "model": "FLOW_V2", "nodes": []any{
			object{"id": "start", "type": "START", "name": "start", "start": cfg},
			object{"id": "review", "type": "SOURCE_REVIEW", "name": "review"},
			object{"id": "clone", "type": "CHECKOUT", "name": "clone", "checkout": object{"fullClone": false}},
			object{"id": "check", "type": "CHECK", "name": "check", "shell": object{"command": "echo private-check"}},
			object{"id": "end", "type": "END", "name": "end"},
		}, "edges": []any{object{"from": "start", "to": "review"}, object{"from": "review", "to": "clone"}, object{"from": "clone", "to": "check"}, object{"from": "check", "to": "end"}}}
		def := object{"canvas": selectFields(flow, "model", "nodes", "edges"), "flows": []any{flow}}
		f.put(t, "insert into execution_graphs(id,project_id,revision,published_version,draft_json,created_at,updated_at) values(?,?,1,1,'{}',0,0)", project, project)
		f.put(t, "insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,1,1,?,0,'u')", uuid.NewString(), project, encode(def))
		c := f.post(t, "conversations", object{"title": "checkout", "mode": "CONFIRM"}, 201)
		propose := func() string {
			t.Helper()
			turn, err := q.startChat(chatInput{conversation: field(c, "id"), text: "checkout", requestID: uuid.NewString()})
			if err != nil {
				t.Fatal(err)
			}
			call := agentToolCall{ID: "checkout"}
			call.Function.Name, call.Function.Arguments = agentFlowTool, encode(object{"projectId": project, "flowId": "start", "version": 1})
			reply, err := turn.dispatch(q, call)
			if err != nil || !strings.Contains(reply, "PENDING_CONFIRMATION") {
				t.Fatal(err, reply)
			}
			if err = turn.close(q, turnComplete, "待审批"); err != nil {
				t.Fatal(err)
			}
			s := encode(turn.proposal)
			for _, secret := range []string{url, "fixture-git", password, "private-check"} {
				if strings.Contains(s, secret) {
					t.Fatal("private Git data exposed")
				}
			}
			if !strings.Contains(s, repo) || !strings.Contains(s, "requireCodeReview") {
				t.Fatal("missing source or review gate")
			}
			return "proposals/" + field(turn.proposal, "id")
		}
		p := propose()
		second := advance()
		f.post(t, p+"/confirm", object{}, 409)
		var n int
		if err := q.row("select count(*) from execution_flow_runs").Scan(&n); err != nil || n != 0 {
			t.Fatal("started a different commit", err)
		}
		f.post(t, p+"/reject", object{}, 201)
		p = propose()
		result := f.post(t, p+"/confirm", object{}, 201)
		id := field(obj(result["graphRun"]), "id")
		var raw string
		if err := q.row("select inputs_json from execution_flow_runs where id=?", id).Scan(&raw); err != nil || !strings.Contains(raw, second) || strings.Contains(raw, first) {
			t.Fatal("incorrect source pin", err)
		}
		if err := q.api.GraphRunner.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := q.row("select count(*) from execution_node_runs where run_id=? and node_id='review' and status='WAITING'", id).Scan(&n); err != nil || n != 1 {
			t.Fatal("source review gate skipped", err)
		}
		if err := q.row("select count(*) from tasks").Scan(&n); err != nil || n != 0 {
			t.Fatal("task launched before source review", err)
		}
	})
}
