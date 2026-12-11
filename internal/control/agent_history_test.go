package control

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func testConversationHistory(t *testing.T, q *request, owner, foreignID string, call func(string, string, object, int) *httptest.ResponseRecorder) {
	t.Helper()
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	id, host := uuid.NewString(), uuid.NewString()
	url := "ai/conversations/" + id + "/messages"
	call("GET", "ai/conversations/"+foreignID+"/messages", nil, 404)
	call("GET", "ai/conversations/bad-id/messages", nil, 404)
	put("insert into servers(id,name,host,username,created_at,updated_at) values(?,'history','example.invalid','user',0,0)", host)
	defer put("delete from servers where id=?", host)
	put("insert into ai_conversations(id,user_id,title,permission_mode,resources_json,created_at,updated_at) values(?,?,'history','CONFIRM','[]',0,0)", id, owner)
	defer put("delete from ai_conversations where id=?", id)
	read := func() []object {
		t.Helper()
		var v struct{ Data []object }
		if err := json.Unmarshal(call("GET", url, nil, 200).Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v.Data
	}
	if v := read(); v == nil || len(v) != 0 {
		t.Fatal(v)
	}
	var at int
	add := func(role string, content object, meta any) {
		at++
		put("insert into ai_messages(id,conversation_id,role,content_json,tool_call_json,created_at) values(?,?,?,?,?,?)", uuid.NewString(), id, role, encode(content), meta, at)
	}
	defer put("delete from ai_messages where conversation_id=?", id)
	add("PAGE_CONTEXT", object{"kind": "COMMAND_TARGETS", "serverIds": []string{host}}, nil)
	add("USER", object{"text": "question", "requestId": "restore-turn"}, `{"kind":"model-request-failed"}`)
	add("TOOL", object{"text": "legacy inspection", "name": "inspect_servers"}, nil)
	add("ASSISTANT", object{"text": "derived answer"}, nil)
	add("TOOL", object{"text": "legacy change", "name": "execute_command"}, nil)
	add("ASSISTANT", object{"text": "derived change"}, nil)
	scope := fmt.Sprintf(`{"serverIds":["%s"],"deniedActions":["execute_command"]}`, host)
	put("insert into ai_permission_policies(id,scope_type,scope_key,mode,scope_json,created_at,updated_at) values(?,'SYSTEM','system','CONFIRM',?,0,0)", uuid.NewString(), scope)
	defer put("delete from ai_permission_policies where scope_key='system'")
	// JSON.stringify([owner,"ADMIN",[["system","CONFIRM",scopeJSON]]]) from the old writer.
	encodedScope, _ := json.Marshal(scope)
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf(`["%s","ADMIN",[["system","CONFIRM",%s]]]`, owner, encodedScope))))
	prop := uuid.NewString()
	put("insert into ai_action_proposals(id,created_by,conversation_id,action_type,payload_json,preview_json,risk_level,status,expires_at,created_at) values(?,?,?,'initialize_component','{}','{}','UNKNOWN','PENDING',1,0)", prop, owner, id)
	defer put("delete from ai_action_proposals where id=?", prop)
	raw := `{"status":"PENDING_CONFIRMATION","proposalId":"preview","expiresAt":10,"preview":{"secret":"private"}}`
	add("TOOL", object{"text": raw, "accessKey": fingerprint}, nil)
	meta := encode(object{"Kind": "tool-receipt-v1", "Mode": "CONFIRM", "ResourcesHash": "old-focus", "State": "running", "Proposal": prop})
	add("TOOL", object{"text": "old-running", "accessKey": fingerprint}, meta)
	add("ASSISTANT", object{"text": "after marked"}, nil)
	add("USER", object{"text": "another turn", "requestId": "completed"}, `{"kind":"model-request-complete"}`)
	v := read()
	if len(v) != 9 || v[0]["turnState"] != "RETRYABLE" || v[0]["retryRunId"] != "restore-turn" || v[8]["turnState"] != "COMPLETED" {
		t.Fatal(v)
	}
	expected := []string{"question", "legacy inspection", "derived answer", unverifiedHistory, unverifiedHistory, `{"status":"PENDING_CONFIRMATION","proposalId":"preview","expiresAt":10}`, `{"status":"RECONCILE","proposalId":"` + prop + `","proposalStatus":"PENDING"}`, unverifiedHistory, "another turn"}
	for i, want := range expected {
		if v[i]["content"] != want {
			t.Fatalf("message %d: %#v", i, v[i])
		}
	}
	put("update ai_conversations set permission_mode='READ_ONLY' where id=?", id)
	if v = read(); v[6]["content"] != revokedHistory {
		t.Fatal(v[6])
	}
	put("update users set role='VIEWER' where id=?", owner)
	defer put("update users set role='ADMIN' where id=?", owner)
	if v = read(); v[0]["content"] != "question" || v[1]["content"] != unverifiedHistory || v[5]["content"] != revokedHistory {
		t.Fatal(v)
	}
	put("update ai_permission_policies set scope_json=? where scope_key='system'", `{"serverIds":[]}`)
	call("GET", url, nil, 403)
	put("update servers set is_active=0 where id=?", host)
	call("GET", url, nil, 404)
}
