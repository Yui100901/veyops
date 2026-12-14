package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestAgentOutputLimit(t *testing.T) {
	entry := os.Getenv("VEYOPS_TEST_AGENT_ENTRY")
	if entry == "" {
		t.Skip("set VEYOPS_TEST_AGENT_ENTRY to the compiled optional Agent")
	}
	t.Setenv("VEYOPS_AI_AGENT_ENTRY", entry)
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		project := uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", project)
		tool := func(id, args string) object {
			return object{"content": nil, "tool_calls": []object{{"id": id, "type": "function", "function": object{"name": draftGraphTool, "arguments": args}}}}
		}
		args := encode(object{"projectId": project, "name": "demo", "buildCommand": "true"})
		type step struct {
			budget   int
			response string
		}
		for _, tc := range []struct {
			name, mode    string
			steps         []step
			status, tools int
			text          string
		}{
			{"complete_call_truncated", "READ_ONLY", []step{{4096, "truncated-draft"}, {8192, "draft"}, {4096, "answer"}}, 201, 1, "done"},
			{"partial_args", "READ_ONLY", []step{{4096, "partial"}, {8192, "answer"}}, 201, 0, "done"},
			{"still_truncated", "READ_ONLY", []step{{4096, "empty"}, {8192, "partial"}}, 502, 0, "分步生成"},
			{"invalid_arguments", "READ_ONLY", []step{{4096, "invalid"}}, 502, 0, "AI 工具调用无效"},
			{"one_retry_per_turn", "READ_ONLY", []step{{4096, "empty"}, {8192, "draft"}, {4096, "partial"}}, 201, 1, "候选草稿"},
			{"keep_prior_receipt", "READ_ONLY", []step{{4096, "draft"}, {4096, "empty"}, {8192, "answer"}}, 201, 1, "done"},
			{"provider_unavailable", "READ_ONLY", []step{{4096, "unavailable"}}, 502, 0, "AI 服务请求失败"},
			{"recheck_authorization", "CONFIRM", []step{{4096, "revoke"}}, 409, 0, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := f.post(t, "conversations", object{"title": tc.name, "mode": tc.mode}, 201)
				var calls atomic.Int32
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var input struct {
						Tokens   int `json:"max_tokens"`
						Messages []object
					}
					if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
						t.Error(err)
						return
					}
					i := int(calls.Add(1)) - 1
					if i >= len(tc.steps) {
						t.Errorf("unexpected extra call %d", i+1)
						http.Error(w, "extra call", 500)
						return
					}
					s := tc.steps[i]
					if input.Tokens != s.budget {
						t.Errorf("call %d: token limit %d, want %d", i+1, input.Tokens, s.budget)
					}
					if strings.Contains(encode(input.Messages), "never-dispatch") {
						t.Error("truncated choice leaked into context")
					}
					reason := "length"
					message := object{"content": nil, "reasoning_content": "never-dispatch"}
					switch s.response {
					case "truncated-draft":
						message = tool("never-dispatch", args)
					case "draft":
						reason, message = "tool_calls", tool("accepted", args)
					case "answer":
						reason, message = "stop", object{"content": "done"}
					case "empty":
						// The model spent all tokens on reasoning.
					case "partial":
						message = tool("never-dispatch", "{")
					case "invalid":
						reason, message = "tool_calls", tool("never-dispatch", "{")
					case "unavailable":
						http.Error(w, "unavailable", 503)
						return
					case "revoke":
						if _, err := f.q.exec("update ai_conversations set permission_mode='READ_ONLY' where id=?", c["id"]); err != nil {
							t.Error(err)
						}
					default:
						t.Errorf("unknown response %q", s.response)
					}
					_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": message, "finish_reason": reason}}})
				}))
				defer provider.Close()
				f.post(t, "providers", object{"name": tc.name, "model": "fixture", "baseUrl": provider.URL + "/v1", "apiKey": "fixture-limit-key", "enabled": true, "timeoutSeconds": 10}, 201)
				req := object{"message": "draft", "conversationId": c["id"], "runId": uuid.NewString()}
				resp := f.do("POST", "chat", req)
				if resp.Code != tc.status || !strings.Contains(resp.Body.String(), tc.text) || strings.Contains(resp.Body.String(), "never-dispatch") {
					t.Fatalf("got %d %s", resp.Code, resp.Body.String())
				}
				if tc.status == 201 {
					f.post(t, "chat", req, 201)
				}
				var count int
				if err := f.q.row("select count(*) from ai_messages where conversation_id=? and role='TOOL'", c["id"]).Scan(&count); err != nil || count != tc.tools || int(calls.Load()) != len(tc.steps) {
					t.Fatalf("got %d calls, %d tools, want %d, %d: %v", calls.Load(), count, len(tc.steps), tc.tools, err)
				}
			})
		}
	})
}
