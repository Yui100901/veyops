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
			case 6:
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
			if i == 3 {
				f.post(t, "chat", req, 502)
			} else {
				reply := f.post(t, "chat", req, 201)
				if !strings.Contains(field(reply, "message"), "候选草稿") || !strings.Contains(field(reply, "message"), "上限") {
					t.Fatal("missing partial result notice", reply)
				}
				f.post(t, "chat", req, 201)
			}
			if int(calls.Load()) != i*6 {
				t.Fatalf("unexpected model calls: %d", calls.Load())
			}
		}
	})
}
