package control

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func testConversationAPI(t *testing.T, q *request, project, owner string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	exec := func(s string, args ...any) {
		t.Helper()
		if _, err := q.exec(s, args...); err != nil {
			t.Fatal(err)
		}
	}
	ref := object{"kind": "PROJECT", "id": project}
	body := object{"title": "saved apiKey=secret-123", "mode": "FULL_CONTROL", "resources": []object{ref}}
	stored := data(call("POST", "ai/conversations", body, 201))
	if stored["title"] != "saved apiKey=[REDACTED]" || stored["effectiveMode"] != "FULL_CONTROL" || len(stored["resources"].([]any)) != 1 {
		t.Fatal(stored)
	}
	call("POST", "ai/conversations", object{"resources": []object{ref, ref}}, 400)
	call("POST", "ai/conversations", object{"resources": []object{{"kind": "TASK", "id": uuid.NewString()}}}, 404)
	exec("update ai_conversations set project_id=? where id=?", project, stored["id"])
	exec("insert into ai_messages(id,conversation_id,role,content_json,created_at) values(?,?,'PAGE_CONTEXT',?,0)", uuid.NewString(), stored["id"], encode(object{"kind": "SERVICE", "serviceId": uuid.NewString()}))
	other := uuid.NewString()
	exec("insert into users(id,username,password_hash,role,created_at,updated_at) values(?,'other-conversation-user','x','VIEWER',0,0)", other)
	exec("insert into ai_conversations(id,user_id,title,permission_mode,resources_json,created_at,updated_at) values(?,?,'private','READ_ONLY','[]',0,0)", uuid.NewString(), other)
	list := func() []object {
		var v struct{ Data []object }
		if err := json.Unmarshal(call("GET", "ai/conversations", nil, 200).Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v.Data
	}
	call("PATCH", "ai/policies", object{"mode": "CONFIRM", "projectIds": []string{project}}, 200)
	v := list()
	if len(v) != 1 || v[0]["effectiveMode"] != "CONFIRM" || v[0]["context"].(object)["kind"] != "SERVICE" {
		t.Fatal(v)
	}
	call("PATCH", "ai/policies", object{"mode": "READ_ONLY", "projectIds": []string{}}, 200)
	if len(list()) != 0 {
		t.Fatal("revoked project or another user's title visible")
	}
	call("POST", "ai/conversations", body, 403)
	exec("delete from ai_permission_policies where scope_key='system'")
	exec("update users set role='VIEWER' where id=?", owner)
	call("POST", "ai/conversations", body, 403)
	if v = list(); len(v) != 1 || v[0]["effectiveMode"] != "READ_ONLY" {
		t.Fatal(v)
	}
	exec("update users set role='ADMIN' where id=?", owner)
	checkAgentProposalViews(t, q, owner, other, project, field(stored, "id"), call)
}

func TestConversationTaskRepositoryScope(t *testing.T) {
	payload := object{
		"steps":            []any{object{"command": "repositoryId=secret"}},
		"simplifiedAction": object{"plan": object{"sources": []any{object{"source": object{"repositoryId": "tracked"}}}}},
		"graphModule":      object{"environmentFile": object{"repositoryId": "environment"}},
		"pipeline":         object{"artifactSources": []any{object{"repositoryId": "00000000-0000-4000-8000-000000000000"}}},
	}
	got := taskConversationRepos(payload)
	if len(got) != 2 || got[0] != "environment" || got[1] != "tracked" {
		t.Fatal(got)
	}
}
