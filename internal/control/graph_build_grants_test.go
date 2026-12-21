package control

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
)

// Runs inside TestGraphGitCheckout against a real ephemeral Git remote,
// isolated SSH workspace and worker on both SQL dialects.
func testBuildGrants(t *testing.T, f *ruleFixture, repo, home string, await func(string, string)) {
	t.Helper()
	t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "API")
	const secret = "fixture-git-private-dependency-4283"
	var used atomic.Int32
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(403)
			return
		}
		used.Add(1)
		w.WriteHeader(200)
	}))
	defer registry.Close()
	credential := uuid.NewString()
	env, err := f.q.api.Vault.Seal(map[string]string{"value": secret})
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'build','CUSTOM_SECRET',?,?,?,'u',0,0)", credential, env.Ciphertext, env.Nonce, env.Tag)
	f.put(t, "update servers set automatic_execution_credential_nonce=(select nonce from credentials where id=servers.credential_id)")
	cfg := object{"execution": object{"serverId": f.server}, "sources": []any{object{"id": "source", "repositoryId": repo, "ref": object{"kind": "BRANCH", "value": "main"}}}}
	cmd := `if test -f "$HOME/spill"; then printf '%s' "$BUILD_TOKEN" > "$VEYOPS_WORKSPACE/dependency.config"; exit 0; fi
test -n "$BUILD_TOKEN" && test "$(cat "$BUILD_FILE")" = "$BUILD_TOKEN" && printf '%s\n' "$BUILD_TOKEN" && curl -fsS --config - <<EOF
url = "` + registry.URL + `"
header = "Authorization: Bearer $BUILD_TOKEN"
EOF`
	flow := object{"id": "start", "name": "trusted", "model": "FLOW_V2", "nodes": []any{
		object{"id": "start", "name": "start", "type": "START", "start": cfg},
		object{"id": "clone", "name": "clone", "type": "CHECKOUT"},
		object{"id": "packages", "name": "packages", "type": "BUILD", "build": object{"installCommand": cmd, "buildCommand": `test -z "$BUILD_TOKEN$BUILD_FILE" && printf done > "$HOME/compiled"`}},
		object{"id": "check", "name": "verify", "type": "CHECK", "shell": object{"command": `test -z "$BUILD_TOKEN$BUILD_FILE"`}},
		object{"id": "end", "name": "end", "type": "END", "finish": object{"workspaceRetention": "ALWAYS_CLEAN"}},
	}, "edges": []any{object{"from": "start", "to": "clone"}, object{"from": "clone", "to": "packages"}, object{"from": "packages", "to": "check"}, object{"from": "check", "to": "end"}}}
	def := object{"canvas": object{"model": "FLOW_V2"}, "flows": []any{flow}}
	f.put(t, "insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,2,2,?,0,'u')", uuid.NewString(), f.project, encode(def))
	f.put(t, "update execution_graphs set draft_json=?,revision=2,published_version=2", encode(def))
	grant := object{"credentialId": credential, "key": "BUILD_TOKEN", "nodeId": "packages", "step": "install", "delivery": "VALUE", "purpose": "download dependency"}
	file := object{"credentialId": credential, "key": "BUILD_FILE", "nodeId": "packages", "step": "install", "delivery": "FILE", "purpose": "dependency config"}
	b := object{"name": "trusted", "version": 2, "kind": "API", "flowId": "start", "enabled": true, "buildGrants": []any{grant, file}}
	f.post(t, "", b, 403)
	f.put(t, "update users set role='ADMIN' where id='u'")
	f.post(t, "", b, 409)
	for k, bad := range (object{"nodeId": "other", "step": "script", "key": "PATH", "credentialId": uuid.NewString(), "delivery": "SSH_KEY_FILE"}) {
		prev := grant[k]
		grant[k] = bad
		if p := f.post(t, "/preflight", b, 200); p["eligible"] != false {
			t.Fatalf("invalid %s accepted", k)
		}
		grant[k] = prev
	}
	p := f.post(t, "/preflight", b, 200)
	if p["eligible"] != true || at(p, "grantReview", "ref") != "refs/heads/main" {
		t.Fatal(p)
	}
	b["expectedGrantHash"] = at(p, "grantReview", "digest")
	grant["step"] = "build"
	f.post(t, "", b, 409)
	grant["step"] = "install"
	saved := f.post(t, "", b, 201)
	if strings.Contains(encode(saved), env.Nonce) || strings.Contains(encode(p), secret) {
		t.Fatal("exposed build credentials")
	}
	path := "/" + field(saved, "id")
	invoke := func() object { return f.post(t, path+"/invoke", object{"eventId": uuid.NewString()}, 202) }
	if bad := f.post(t, path+"/invoke", object{"eventId": uuid.NewString(), "ref": "refs/heads/untrusted", "repositoryId": repo}, 202); bad["status"] != "REJECTED" {
		t.Fatal("untrusted branch", bad)
	}
	if bad := f.post(t, path+"/invoke", object{"eventId": uuid.NewString(), "ref": "refs/heads/main", "repositoryId": uuid.NewString()}, 202); bad["status"] != "REJECTED" {
		t.Fatal("untrusted repository", bad)
	}
	f.count(t, "audit_logs where action='credential.build.use'", 0)
	r := invoke()
	if r["status"] != "QUEUED" {
		t.Fatal(r)
	}
	await(field(r, "runId"), "SUCCESS")
	if v, e := os.ReadFile(filepath.Join(home, "compiled")); e != nil || string(v) != "done" || used.Load() != 1 {
		t.Fatal("credential not confined to installation", e, used.Load())
	}
	f.count(t, "audit_logs where action='credential.build.use' and resource_id=?", 2, credential)
	f.count(t, "execution_flow_runs where inputs_json like ?", 0, "%"+secret+"%")
	f.count(t, "audit_logs where details_json like ?", 0, "%"+secret+"%")
	if err = os.WriteFile(filepath.Join(home, "spill"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	spill := invoke()
	if spill["status"] != "QUEUED" {
		t.Fatal(spill)
	}
	await(field(spill, "runId"), "FAILED")
	if _, err = os.Stat(filepath.Join(home, ".veyops", "workspace", "graph-git", field(spill, "runId"), "dependency.config")); !os.IsNotExist(err) {
		t.Fatal("build credential left in workspace", err)
	}
	checkGrant := func(want error) {
		t.Helper()
		tx, e := f.q.api.Database.BeginTx(t.Context(), nil)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback()
		if e = taskworker.CheckGraphAutomation(t.Context(), tx, field(r, "runId")); e != want {
			t.Fatalf("runtime recheck %v, expected %v", e, want)
		}
	}
	checkGrant(nil)
	f.put(t, "update credentials set nonce='rotated' where id=?", credential)
	checkGrant(taskworker.ErrLease)
	list := f.call(t, "GET", f.base, nil, nil)
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"requiresAuthorization":true`) {
		t.Fatal("missing rotation impact", list.Code)
	}
	if invoke()["status"] != "REJECTED" {
		t.Fatal("rotated credential reused")
	}
	f.post(t, "", b, 409)
	f.put(t, "update credentials set status='DISABLED' where id=?", credential)
	if f.post(t, "/preflight", b, 200)["eligible"] == true {
		t.Fatal("disabled credential accepted")
	}
	ruleResponse(t, f.call(t, "PATCH", f.base+path, object{"name": "trusted", "kind": "API", "flowId": "start", "enabled": false}, nil), 200)
	f.count(t, "execution_graph_triggers where enabled=1 and id=?", 0, saved["id"])
}
