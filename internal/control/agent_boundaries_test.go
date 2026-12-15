package control

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/agentreceipt"
	"github.com/google/uuid"
)

func TestAgentModelBoundary(t *testing.T) {
	if got := redactModelText("E KEY", "KEY", "E", "E"); got != "[REDACTED] [REDACTED]" {
		t.Fatal("replacement text was reprocessed", got)
	}
	const secret = "private-key"
	good := object{"id": "tool", "type": "function", "function": object{"name": "list_projects", "arguments": "{}", "metadata": secret}}
	out, err := modelCandidate(object{"content": secret, "tool_calls": []object{good}, "reasoning_content": secret}, []string{secret}, true)
	if err != nil || strings.Contains(encode(out), secret) || len(out.Calls) != 1 || out.Calls[0].Function.Name != "list_projects" {
		t.Fatal("invalid projection", err)
	}
	for _, bad := range []object{
		{"content": object{"nested": secret}},
		{"content": []string{secret}},
		{"tool_calls": []object{{"id": object{"nested": secret}, "type": "function", "function": good["function"]}}},
		{"tool_calls": []object{{"id": "call", "type": "function", "function": object{"name": "list_projects", "arguments": `{"private-\u006bey":true}`}}}},
	} {
		if _, err := modelCandidate(bad, []string{secret}, true); err == nil {
			t.Fatal("malformed provider reply reached IPC")
		}
	}
}

func TestAgentHistoryLease(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		id := field(f.post(t, "conversations", object{"title": "lease"}, 201), "id")
		f.put(t, "insert into ai_messages(id,conversation_id,role,content_json,created_at) values('turn-orphan',?,'USER',?,1)", id, encode(object{"text": "receipt", "requestId": "orphan"}))
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,'{}',?)", agentreceipt.ChatKey(id), now())
		check := func(want string) {
			t.Helper()
			resp := f.do("GET", "conversations/"+id+"/messages", nil)
			var body struct{ Data []object }
			if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil || len(body.Data) != 1 || body.Data[0]["turnState"] != want || body.Data[0]["retryRunId"] != nil {
				t.Fatal(resp.Code, resp.Body.String(), err)
			}
		}
		check("RECEIVED")
		f.put(t, "update system_settings set updated_at=1 where key=?", agentreceipt.ChatKey(id))
		check("INTERRUPTED")
		if f.messageState(t, "turn-orphan") != "" {
			t.Fatal("history read modified the original receipt")
		}
	})
}

func TestAgentGraphTaskRepositoryGrant(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		project, _, _ := seedFailureSettings(t, f)
		graph, run, task, node, token, host, repo := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,'{}',1,1)", graph, project)
		f.put(t, "insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_by,created_at) values(?,?,1,1,?,'u',1)", uuid.NewString(), graph, encode(object{"flows": []object{{"id": "start"}}}))
		snapshot := object{"commandToken": token, "simplified": object{"placement": object{"target": object{"id": host}}, "sources": []object{{"source": object{"repositoryId": repo}}}}}
		f.put(t, `insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,execution_server_id)
			values(?,?,?,1,'start','test','u','one','request','hash',?,'FAILED',1,?)`, run, project, graph, encode(snapshot), host)
		payload := object{"graphCommand": object{"runId": run, "nodeRowId": node, "token": token}, "targets": []sshTarget{{ID: host}}}
		f.put(t, `insert into tasks(id,task_type,status,project_id,created_by,idempotency_key,payload_json,created_at,updated_at)
			values(?,'GRAPH_MODULE','FAILED',?,'u',?,?,1,1)`, task, project, "execution-flow:"+node+":go-command-v1", encode(payload))
		f.put(t, `insert into execution_node_runs(id,run_id,node_id,name,node_type,position,status,log,task_id) values(?,?,'build','build','BUILD',1,'FAILED','',?)`, node, run, task)
		ref := object{"kind": "TASK", "id": task}
		f.post(t, "conversations", object{"title": "task-context", "resources": []object{ref}}, 201)
		if resp := f.do("PATCH", "policies", object{"mode": "CONFIRM", "repositoryIds": []string{uuid.NewString()}}); resp.Code != 200 {
			t.Fatal(resp.Body.String())
		}
		if err := f.q.checkConversationAction(ref, diagnoseTool); err == nil {
			t.Fatal("denied graph repository read")
		}
		if resp := f.do("GET", "conversations", nil); resp.Code != 200 || strings.Contains(resp.Body.String(), "task-context") {
			t.Fatal(resp.Body.String())
		}
	})
}
