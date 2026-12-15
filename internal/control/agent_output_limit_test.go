package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
)

func TestAgentTextTail(t *testing.T) {
	if got := agentTextTail("短文"); got != "短文" {
		t.Fatal(got)
	}
	for _, ending := range []string{"结束", "结束!", "结束!!", "结束!!!"} {
		tail := agentTextTail("开头" + strings.Repeat("🧪", agentHistoryBytes/4) + ending)
		if !utf8.ValidString(tail) || len(tail) > agentHistoryBytes || !strings.HasSuffix(tail, ending) || strings.Contains(tail, "开头") {
			t.Fatal("long text tail dropped the ending or split a Unicode character")
		}
	}
}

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
		for _, tc := range []struct {
			name, mode    string
			steps         []string
			status, tools int
			text          string
		}{
			{"fallback_text", "READ_ONLY", []string{"prefix", "unavailable", "suffix"}, 201, 0, "前文后文"},
			{"fallback_reject_tool", "READ_ONLY", []string{"prefix", "unavailable", "draft"}, 502, 0, "响应格式无效"},
			{"continue_text", "READ_ONLY", []string{"prefix", "suffix"}, 201, 0, "前文后文"},
			{"text_still_incomplete", "READ_ONLY", []string{"prefix", "second-prefix"}, 201, 0, "回复「继续」"},
			{"continued_text_only", "READ_ONLY", []string{"prefix", "draft"}, 502, 0, "响应格式无效"},
			{"repeat_prefix", "READ_ONLY", []string{"prefix", "repeat"}, 201, 0, "前文后文"},
			{"redact_join", "READ_ONLY", []string{"split-key", "key-tail"}, 201, 0, "[REDACTED]"},
			{"complete_call_truncated", "READ_ONLY", []string{"truncated-draft", "draft", "answer"}, 201, 1, "done"},
			{"partial_args", "READ_ONLY", []string{"partial", "answer"}, 201, 0, "done"},
			{"still_truncated", "READ_ONLY", []string{"empty", "partial"}, 502, 0, "分步生成"},
			{"invalid_arguments", "READ_ONLY", []string{"invalid"}, 502, 0, "AI 工具调用无效"},
			{"one_retry_per_turn", "READ_ONLY", []string{"empty", "draft", "partial"}, 201, 1, "候选草稿"},
			{"keep_prior_receipt", "READ_ONLY", []string{"draft", "empty", "answer"}, 201, 1, "done"},
			{"provider_unavailable", "READ_ONLY", []string{"unavailable"}, 502, 0, "AI 服务请求失败"},
			{"recheck_authorization", "CONFIRM", []string{"revoke"}, 409, 0, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := f.post(t, "conversations", object{"title": tc.name, "mode": tc.mode}, 201)
				var calls atomic.Int32
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var input struct {
						Tokens           json.RawMessage `json:"max_tokens"`
						CompletionTokens json.RawMessage `json:"max_completion_tokens"`
						Tools            []object
						Messages         []object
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
					if input.Tokens != nil || input.CompletionTokens != nil {
						t.Errorf("call %d: unexpected token cap", i+1)
					}
					textOnly := i > 0 && (tc.steps[0] == "prefix" || tc.steps[0] == "split-key")
					if textOnly {
						if len(input.Tools) != 0 || len(input.Messages) < 3 || input.Messages[len(input.Messages)-2]["role"] != "assistant" || !strings.Contains(field(input.Messages[len(input.Messages)-1], "content"), "接续") {
							t.Error("unsafe text continuation")
						}
					} else if len(input.Tools) == 0 {
						t.Error("missing authorized tools")
					}
					if i > 0 && (tc.steps[i-1] == "partial" || tc.steps[i-1] == "empty" || tc.steps[i-1] == "truncated-draft") && !strings.Contains(field(input.Messages[len(input.Messages)-1], "content"), "精简") {
						t.Error("missing recovery instruction")
					}
					if strings.Contains(encode(input.Messages), "never-dispatch") {
						t.Error("truncated choice leaked into context")
					}
					reason := "length"
					message := object{"content": nil, "reasoning_content": "never-dispatch"}
					switch s {
					case "prefix":
						message = object{"content": "前文", "tool_calls": []object{}}
					case "suffix":
						reason, message = "stop", object{"content": "后文"}
					case "repeat":
						reason, message = "stop", object{"content": "前文后文"}
					case "second-prefix":
						message = object{"content": "后文"}
					case "split-key":
						message = object{"content": "fixture-li"}
					case "key-tail":
						reason, message = "stop", object{"content": "mit-key"}
					case "truncated-draft":
						message = tool("never-dispatch", args)
						message["content"] = "never-dispatch"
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
						t.Errorf("unknown response %q", s)
					}
					_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": message, "finish_reason": reason}}})
				}))
				defer provider.Close()
				register := func(name string) {
					model := f.post(t, "providers", object{"name": name, "model": name, "baseUrl": provider.URL + "/v1", "apiKey": "fixture-limit-key", "enabled": true, "timeoutSeconds": 10}, 201)
					t.Cleanup(func() {
						if w := f.do("DELETE", "providers/"+field(model, "id"), nil); w.Code != 200 {
							t.Errorf("remove test model: %d", w.Code)
						}
					})
				}
				register(tc.name)
				if strings.HasPrefix(tc.name, "fallback_") {
					register("backup")
				}
				req := object{"message": "draft", "conversationId": c["id"], "runId": uuid.NewString()}
				resp := f.do("POST", "chat", req)
				if resp.Code != tc.status || !strings.Contains(resp.Body.String(), tc.text) || strings.Contains(resp.Body.String(), "never-dispatch") || strings.Contains(resp.Body.String(), "fixture-limit-key") || strings.Contains(resp.Body.String(), "前文前文") {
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
