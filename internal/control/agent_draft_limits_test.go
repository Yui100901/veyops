package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestAgentDraftRoundLimit(t *testing.T) {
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
		var calls atomic.Int32
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var input struct{ Messages []object }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
				return
			}
			n := int(calls.Add(1))
			last := field(input.Messages[len(input.Messages)-1], "content")
			name, args := "list_projects", object{}
			switch n {
			case 1:
				name, args = draftGraphTool, object{"projectId": project, "name": "test", "buildCommand": "true", "newService": object{"name": "test", "serviceType": "WEB", "slug": "invalid_slug"}}
			case 2:
				if !strings.Contains(last, "newService") || strings.Contains(last, "invalid_slug") {
					t.Errorf("missing or unsafe validation hint: %s", last)
				}
			case 3:
				name, args = draftGraphTool, object{"projectId": project, "name": "test", "buildCommand": "set -euo pipefail\necho private-marker"}
			case 4:
				if !strings.Contains(last, "/bin/sh") || !strings.Contains(last, "pipefail") || strings.Contains(last, "private-marker") {
					t.Errorf("missing or unsafe shell guidance: %s", last)
				}
			case 5:
				name, args = draftGraphTool, object{"projectId": project, "name": "test", "steps": []object{{"name": "check", "kind": "CHECK", "command": "if true; then echo private-marker"}}}
			case 6:
				if !strings.Contains(last, "steps[0].command") || !strings.Contains(last, "Shell") || strings.Contains(last, "private-marker") {
					t.Errorf("missing or unsafe syntax correction: %s", last)
				}
				name, args = draftGraphTool, object{"projectId": project, "name": "test", "buildCommand": "true"}
			case 7:
				name, args = suggestPlanTool, object{"name": "check", "steps": []object{{"name": "status", "command": "uname -s"}}}
			case 18:
				name, args = draftGraphTool, object{"projectId": project, "name": "incomplete"}
			}
			call := object{"id": "call-" + strconv.Itoa(n), "type": "function", "function": object{"name": name, "arguments": encode(args)}}
			msg := object{"content": nil, "tool_calls": []object{call}}
			_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": msg}}})
		}))
		defer model.Close()
		f.post(t, "providers", object{"name": "provider", "model": "fixture", "baseUrl": model.URL + "/v1", "apiKey": "fixture-only-key", "enabled": true, "timeoutSeconds": 10}, 201)
		for i := 1; i <= 3; i++ {
			c := f.post(t, "conversations", object{"title": "limit", "mode": "READ_ONLY"}, 201)
			req := object{"message": "draft", "conversationId": c["id"], "runId": uuid.NewString()}
			if i == 1 {
				req["message"] = "请创建构建草稿，仅在失败时触发单独的通知链。"
			}
			if i == 3 {
				f.post(t, "chat", req, 502)
			} else {
				reply := f.post(t, "chat", req, 201)
				if !strings.Contains(field(reply, "message"), "候选草稿") || !strings.Contains(field(reply, "message"), "上限") {
					t.Fatal("missing partial result notice", reply)
				}
				if i == 1 && !strings.Contains(field(reply, "message"), "独立通知链") {
					t.Error("round limit hid the saved candidate's missing failure rule")
				}
				if replay := f.post(t, "chat", req, 201); !strings.Contains(field(replay, "message"), "会话历史") {
					t.Error("replay should point to the existing receipt")
				}
			}
			if int(calls.Load()) != i*6 {
				t.Fatalf("unexpected model calls: %d", calls.Load())
			}
		}
	})
}

func TestAgentDraftLastRoundRepair(t *testing.T) {
	entry := os.Getenv("VEYOPS_TEST_AGENT_ENTRY")
	if entry == "" {
		t.Skip("set VEYOPS_TEST_AGENT_ENTRY to the compiled optional Agent")
	}
	t.Setenv("VEYOPS_AI_AGENT_ENTRY", entry)
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		pid, other := uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'site','site','u',1,1),(?,'other','other','u',1,1)", pid, other)
		var calls atomic.Int32
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var input struct{ Messages, Tools []object }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
				return
			}
			n := int(calls.Add(1))
			name, args := "list_project_resources", object{"projectId": pid}
			switch n % 7 {
			case 6:
				name, args = draftGraphTool, object{"projectId": pid, "name": "app", "buildCommand": "set -euo pipefail\nmake"}
			case 0:
				if len(input.Tools) != 1 || at(input.Tools[0], "function", "name") != draftGraphTool || !strings.Contains(encode(input.Messages), "/bin/sh") {
					t.Error("correction was not restricted to graph drafting")
				}
				name, args = draftGraphTool, object{"projectId": pid, "name": "app", "buildCommand": "set -eu\nmake"}
				if n == 14 {
					args["projectId"] = other
				}
				if n == 21 {
					name = "execute_command"
				}
			}
			call := object{"id": "tool-" + strconv.Itoa(n), "type": "function", "function": object{"name": name, "arguments": encode(args)}}
			_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": object{"tool_calls": []object{call}}}}})
		}))
		defer model.Close()
		f.post(t, "providers", object{"name": "local", "model": "unit", "baseUrl": model.URL + "/v1", "apiKey": "fixture-only-key", "enabled": true, "timeoutSeconds": 12}, 201)
		for i, status := range []int{201, 403, 502} {
			conversation := uuid.NewString()
			f.put(t, "insert into ai_conversations(id,user_id,title,project_id,permission_mode,resources_json,created_at,updated_at) values(?,'u','draft repair',?,'READ_ONLY','[]',1,1)", conversation, pid)
			req := object{"conversationId": conversation, "message": "起草构建链", "runId": uuid.NewString()}
			answer := f.post(t, "chat", req, status)
			if status == 201 {
				if !strings.Contains(field(answer, "message"), "修正") {
					t.Error("missing repair confirmation")
				}
				f.post(t, "chat", req, 201)
			}
			if int(calls.Load()) != 7*(i+1) {
				t.Fatalf("unexpected number of calls: %d", calls.Load())
			}
		}
		for _, table := range []string{"tasks", "ai_action_proposals", "execution_graph_triggers"} {
			var n int
			if err := f.q.row("select count(*) from " + table).Scan(&n); err != nil || n != 0 {
				t.Fatalf("unexpected writes to %s: %v", table, err)
			}
		}
	})
}
