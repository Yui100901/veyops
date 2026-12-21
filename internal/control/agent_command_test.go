package control

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAgentChatCommandApproval(t *testing.T) {
	entry := os.Getenv("VEYOPS_TEST_AGENT_ENTRY")
	if entry == "" {
		t.Skip("set VEYOPS_TEST_AGENT_ENTRY to the compiled optional Agent")
	}
	t.Setenv("VEYOPS_AI_AGENT_ENTRY", entry)
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, testAgentCommand)
}

func testAgentCommand(t *testing.T, driver, loc string) {
	f := setupChat(t, driver, loc)
	cred, host := uuid.NewString(), uuid.NewString()
	f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'ssh','SSH_PASSWORD','x','private-nonce','x','u',0,0)", cred)
	f.put(t, "insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'original','fixture.invalid','ops',?,'fp',0,0)", host, cred)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "private-nonce") || !strings.Contains(string(b), "execute_command") {
			t.Error("bad proposal model context")
			w.WriteHeader(400)
			return
		}
		args := object{"serverIds": []string{host}, "command": "uname -s"}
		tool := object{"id": "same-id", "type": "function", "function": object{"name": "execute_command", "arguments": encode(args)}}
		_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": object{"tool_calls": []object{tool, tool}}}}})
	}))
	defer model.Close()
	f.post(t, "providers", object{"name": "provider", "model": "fixture", "baseUrl": model.URL + "/v1", "apiKey": "agent-only-key-test", "enabled": true, "timeoutSeconds": 10}, 201)
	c := f.post(t, "conversations", object{"title": "approve", "mode": "CONFIRM"}, 201)
	id := field(c, "id")
	message := func() object {
		return object{"message": "请检查内核", "conversationId": id, "runId": uuid.NewString()}
	}
	count := func(query string, count int) {
		t.Helper()
		var n int
		if err := f.q.row("select count(*) from " + query).Scan(&n); err != nil || n != count {
			t.Fatalf("%s count=%d expected=%d err=%v", query, n, count, err)
		}
	}
	propose := func() string {
		t.Helper()
		msg := message()
		r := f.post(t, "chat", msg, 201)
		proposals := items(r["proposals"])
		if len(proposals) != 1 || at(proposals[0], "preview", "command") != "uname -s" || strings.Contains(encode(r), "private-nonce") {
			t.Fatal("bad proposal", r)
		}
		p := field(obj(proposals[0]), "id")
		f.post(t, "chat", msg, 201)
		f.post(t, "chat", message(), 409)
		count("ai_action_proposals where status='PENDING'", 1)
		return "proposals/" + p
	}
	p := propose()
	count("tasks", 0)
	f.post(t, p+"/confirm", object{"command": "other"}, 400)
	f.put(t, "update credentials set nonce='rotated' where id=?", cred)
	f.post(t, p+"/confirm", object{}, 409)
	f.post(t, p+"/reject", object{}, 201)
	f.post(t, p+"/confirm", object{}, 409)
	p = propose()
	if r := f.do("PATCH", "policies", object{"mode": "CONFIRM", "deniedActions": []string{"execute_command"}}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	f.post(t, p+"/confirm", object{}, 403)
	f.post(t, p+"/reject", object{}, 201)
	if r := f.do("PATCH", "policies", object{"mode": "CONFIRM", "serverIds": []string{host}}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	p = propose()
	f.put(t, "update ai_action_proposals set preview_json='{}' where status='PENDING'")
	f.post(t, p+"/confirm", object{}, 409)
	f.post(t, p+"/reject", object{}, 201)
	p = propose()
	f.put(t, "update ai_action_proposals set expires_at=1 where status='PENDING'")
	f.post(t, p+"/confirm", object{}, 409)
	p = propose()
	count("tasks", 0)
	count("ai_action_proposals where status='EXPIRED'", 1)
	// An Agent confirmation cannot substitute for a production review,
	// even if this proposal predates protection on the target.
	env := releaseEnvironment{ID: uuid.NewString(), Name: "production", ProjectID: uuid.NewString(), FlowIDs: []string{"start"}, ServerIDs: []string{host}, Revision: uuid.NewString()}
	policy := releaseProtection{EnvironmentID: env.ID, Revision: uuid.NewString(), ApproverIDs: []string{"u"}}
	f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0),(?,?,0)", resourceEnvironmentPrefix+env.ID, encode(env), releaseProtectionPrefix+env.ID, encode(policy))
	f.post(t, p+"/confirm", object{}, 403)
	count("tasks", 0)
	count("ai_action_proposals where status='PENDING'", 1)
	f.put(t, "delete from system_settings where key in (?,?)", releaseProtectionPrefix+env.ID, resourceEnvironmentPrefix+env.ID)
	// An audit error occurs after the queue insert and approval CAS. A
	// rollback must leave the same proposal pending without an orphan task.
	block, unblock := "create trigger block_approval before insert on audit_logs when new.action='ai.proposal.confirm' begin select raise(abort,'fixture'); end", "drop trigger block_approval"
	if driver == "postgres" {
		block, unblock = "alter table audit_logs add constraint block_approval check (action<>'ai.proposal.confirm')", "alter table audit_logs drop constraint block_approval"
	}
	f.put(t, block)
	f.post(t, p+"/confirm", object{}, 500)
	f.put(t, unblock)
	count("tasks", 0)
	count("ai_action_proposals where status='PENDING'", 1)
	count("audit_logs where action='command.execute'", 0)
	jobs := make(chan *httptest.ResponseRecorder, 3)
	for range 3 {
		go func() { jobs <- f.do("POST", p+"/confirm", object{}) }()
	}
	var taskID string
	for range 3 {
		res := <-jobs
		var result struct{ Data object }
		if res.Code != 201 || json.Unmarshal(res.Body.Bytes(), &result) != nil {
			t.Errorf("confirm %d %s", res.Code, res.Body.String())
			continue
		}
		key, _ := at(result.Data, "task", "id").(string)
		if key == "" || taskID != "" && taskID != key || at(result.Data, "proposal", "taskId") != key || at(result.Data, "proposal", "status") != "APPROVED" {
			t.Error(result.Data)
		}
		taskID = key
	}
	count("tasks", 1)
	count("task_targets", 1)
	count("audit_logs where action='ai.proposal.confirm'", 1)
	count("ai_messages where role='TOOL' and content_json like '%TASK_CREATED%'", 1)
	count("ai_messages where role='TOOL' and content_json like '%PENDING_CONFIRMATION%'", 5)
	count("ai_action_proposals where status='APPROVED'", 1)
	count("ai_action_proposals where payload_json like '%private-nonce%' or policy_snapshot_json like '%private-nonce%'", 0)
}

func TestAgentCommandBoundaries(t *testing.T) {
	site, other := uuid.NewString(), uuid.NewString()
	q := &request{}
	c := ownedConversation{mode: "CONFIRM", page: object{"kind": "COMMAND_TARGETS", "serverIds": []any{site}}}
	for _, o := range []object{
		{"serverIds": []any{other}, "command": "true"},
		{"serverIds": []any{site, site}, "command": "true"},
		{"serverIds": []any{site}, "command": "echo password=example"},
		{"serverIds": []any{site}, "command": "echo 'Authorization: Bearer value'"},
		{"serverIds": []any{site}, "command": "true", "confirmed": true},
		{"serverIds": []any{site}, "command": "  "},
	} {
		if _, _, err := q.prepareAgentCommand("demo", c, nil, o); err == nil {
			t.Fatal("accepted invalid command")
		}
	}
	if !sensitiveToolArguments(`{"command":"a\u0022b"}`, `a"b`) {
		t.Fatal("escaped key not detected")
	}
	if strings.Contains(encodedModelData([]object{{"name": `a"b`}}, `a"b`), `a\"b`) {
		t.Fatal("escaped key not redacted")
	}
}
