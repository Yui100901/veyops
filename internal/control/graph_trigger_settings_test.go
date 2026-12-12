package control

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
)

func testGraphTriggerSettings(t *testing.T, q *request, project, user string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := q.exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	repo, rule := uuid.NewString(), uuid.NewString()
	base := "projects/" + project + "/execution-graph/triggers"
	exec("insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'source','https://example.test/source',0,0)", repo, project)
	def := object{"canvas": object{"model": "FLOW_V2"}, "flows": []object{{"id": "hook", "model": "FLOW_V2", "nodes": []object{{"type": "START", "start": object{"sources": []object{{"id": "src", "repositoryId": repo}}}}, {"operation": "CHECKOUT"}}}}}
	exec("update execution_graphs set draft_json=? where project_id=?", encode(def), project)
	exec("insert into execution_graph_triggers(id,project_id,flow_id,version,name,kind,config_json,enabled,created_by,created_at,updated_at) values(?,?,'hook',2,'hook','WEBHOOK',?,0,?,0,0)", rule, project, encode(object{"webhookProtocol": "GITEA", "unpublished": true}), user)
	exec("insert into execution_graph_source_observations(project_id,flow_id,repository_id,ref,commit_sha,sequence,last_checked_at) values(?,'hook',?,'refs/heads/main','abc',1,20)", project, repo)
	list := func() object {
		t.Helper()
		var out struct{ Data []object }
		response := call("GET", base, nil, 200)
		if err := json.Unmarshal(response.Body.Bytes(), &out); err != nil || len(out.Data) != 1 {
			t.Fatal(out, err)
		}
		return out.Data[0]
	}
	row := list()
	if row["resolvedRepositoryId"] != repo || row["resolvedRef"] != "refs/heads/main" || at(row, "observation", "commitSha") != "abc" || row["version"] != nil {
		t.Fatal(row)
	}
	rotate := base + "/" + rule + "/rotate-secret"
	one := field(data(call("POST", rotate, nil, 201)), "secret")
	credential := field(list(), "credentialId")
	two := field(data(call("POST", rotate, nil, 201)), "secret")
	row = list()
	if len(one) != 43 || len(two) != 43 || one == two || credential == "" || row["credentialId"] != credential || strings.Contains(encode(row), two) || row["credentialNonce"] != nil {
		t.Fatal("webhook rotation or redaction failed")
	}
	var env secrets.Envelope
	if err := q.row("select ciphertext,nonce,auth_tag from credentials where id=?", credential).Scan(&env.Ciphertext, &env.Nonce, &env.Tag); err != nil {
		t.Fatal(err)
	}
	values, err := q.api.Vault.Open(env)
	if err != nil || values["value"] != two {
		t.Fatal("stored webhook secret differs")
	}
	exec("update repositories set default_branch='changed' where id=?", repo)
	if obs := list()["observation"].(object); obs["commitSha"] != nil || obs["resolvedRef"] != "refs/heads/changed" {
		t.Fatal(obs)
	}
	exec("delete from execution_graph_triggers where id=?", rule)
	exec("delete from credentials where id=?", credential)
	exec("delete from execution_graph_source_observations where repository_id=?", repo)
	exec("delete from repositories where id=?", repo)
}
