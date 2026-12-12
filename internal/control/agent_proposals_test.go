package control

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func checkAgentProposalViews(t *testing.T, q *request, owner, other, project, conversation string, call func(string, string, object, int) *httptest.ResponseRecorder) {
	t.Helper()
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var private string
	if err := q.row("select id from ai_conversations where user_id=?", other).Scan(&private); err != nil {
		t.Fatal(err)
	}
	call("GET", "ai/conversations/"+private+"/proposals", nil, 404)
	proposal, foreign, host, repo := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	action := object{"action": "execute_command", "projectId": project, "serverIds": []string{host}, "sourceRepositoryIds": []string{repo}, "conversationId": conversation, "payload": object{"command": "example"}}
	const insert = `insert into ai_action_proposals(id,created_by,conversation_id,action_type,payload_json,preview_json,risk_level,status,expires_at,created_at) values(?,?,?,'execute_command',?,'{"note":"fixture"}','UNKNOWN','PENDING',1,0)`
	put(insert, proposal, owner, conversation, encode(action))
	put(insert, foreign, other, private, encode(action))
	list := func(path string) object {
		t.Helper()
		var v struct{ Data []object }
		if err := json.Unmarshal(call("GET", path, nil, 200).Body.Bytes(), &v); err != nil || len(v.Data) != 1 || v.Data[0]["id"] != proposal {
			t.Fatal(v, err)
		}
		return v.Data[0]
	}
	byConversation := "ai/conversations/" + conversation + "/proposals"
	all := "ai/proposals"
	for _, path := range []string{byConversation, all} {
		p := list(path)
		if p["status"] != "EXPIRED" || obj(p["payload"])["command"] != "example" || obj(p["preview"])["note"] != "fixture" {
			t.Fatal(p)
		}
	}
	var status string
	if err := q.row("select status from ai_action_proposals where id=?", foreign).Scan(&status); err != nil || status != "PENDING" {
		t.Fatal(status, err)
	}
	checkHidden := func() {
		t.Helper()
		p := list(all)
		if p["scopeRevoked"] != true || p["taskId"] != nil || len(obj(p["preview"])) != 0 || len(obj(p["payload"])) != 0 {
			t.Fatal(p)
		}
	}
	for _, policy := range []object{
		{"mode": "CONFIRM", "projectId": project, "repositoryIds": []string{}},
		{"mode": "CONFIRM", "projectId": project, "serverIds": []string{}},
		{"mode": "CONFIRM", "projectId": project, "allowedActions": []string{}},
		{"mode": "CONFIRM", "projectId": project, "actionRules": []object{{"action": "execute_command", "role": "ADMIN", "effect": "DENY", "serverId": host, "minimumTargets": 1}}},
	} {
		call("PATCH", "ai/policies", policy, 200)
		checkHidden()
	}
	call("DELETE", "ai/policies/projects/"+project, nil, 200)
	put("update users set role='VIEWER' where id=?", owner)
	checkHidden()
	put("update users set role='ADMIN' where id=?", owner)
	put("update ai_conversations set permission_mode='READ_ONLY' where id=?", conversation)
	checkHidden()
	put("update ai_conversations set permission_mode='FULL_CONTROL' where id=?", conversation)
	put("update ai_action_proposals set conversation_id=null where id=?", proposal)
	checkHidden()
	rejectPath := "ai/proposals/" + proposal + "/reject"
	call("POST", "ai/proposals/"+foreign+"/reject", nil, 404)
	call("POST", rejectPath, nil, 409)
	put("update ai_action_proposals set status='PENDING' where id=?", proposal)
	call("POST", rejectPath, nil, 409)
	if err := q.row("select status from ai_action_proposals where id=?", proposal).Scan(&status); err != nil || status != "EXPIRED" {
		t.Fatal(status, err)
	}
	put("update ai_action_proposals set status='PENDING',expires_at=? where id=?", now()+60000, proposal)
	for range 2 {
		var v struct{ Data struct{ Proposal object } }
		if err := json.Unmarshal(call("POST", rejectPath, nil, 201).Body.Bytes(), &v); err != nil || v.Data.Proposal["status"] != "REJECTED" || v.Data.Proposal["scopeRevoked"] != true {
			t.Fatal(v, err)
		}
	}
	var count int
	if err := q.row("select count(*) from audit_logs where action='ai.proposal.reject' and resource_id=?", proposal).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	put("delete from ai_action_proposals where id in (?,?)", proposal, foreign)
}
