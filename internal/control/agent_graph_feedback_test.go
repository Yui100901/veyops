package control

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestAgentUnregisteredDraftResource(t *testing.T) {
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
			last := field(input.Messages[len(input.Messages)-1], "content")
			draft := func(id string, args object) object {
				call := object{"id": id, "type": "function", "function": object{"name": draftGraphTool, "arguments": encode(args)}}
				return object{"tool_calls": []object{call}}
			}
			var msg object
			switch calls.Add(1) {
			case 1:
				msg = draft("build", object{"projectId": project, "name": "build", "buildCommand": "make",
					"newArtifacts": []object{{"kind": "DIRECTORY", "name": "site", "slug": "site", "relativePath": "dist"}}})
			case 2:
				receipt, _ := parseObject(last)
				outputs := items(at(receipt, "definition", "proposedArtifacts"))
				if len(outputs) != 1 || !agentPolicyID(field(obj(outputs[0]), "id")) {
					t.Error("missing first draft output")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				msg = draft("deploy", object{"projectId": project, "name": "deploy", "deployCommand": "echo private-marker",
					"artifactIds": []string{field(obj(outputs[0]), "id")}})
			case 3:
				if !strings.Contains(last, "artifactIds") || !strings.Contains(last, "未采用") || strings.Contains(last, "private-marker") {
					t.Error("missing safe guidance about proposed resources")
				}
				msg = object{"content": "已起草构建。产物尚未登记，后续入口需人工配置。"}
			default:
				t.Error("unexpected model call")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": msg}}})
		}))
		defer model.Close()
		f.post(t, "providers", object{"name": "provider", "model": "fixture", "baseUrl": model.URL + "/v1", "apiKey": "fixture-only-key", "enabled": true, "timeoutSeconds": 10}, 201)
		c := f.post(t, "conversations", object{"title": "review", "mode": "READ_ONLY"}, 201)
		req := object{"message": "先构建再分发", "conversationId": c["id"], "runId": uuid.NewString()}
		reply := f.post(t, "chat", req, 201)
		f.post(t, "chat", req, 201)
		if !strings.Contains(field(reply, "message"), "已起草构建") || calls.Load() != 3 {
			t.Fatal("expected final answer and idempotent replay")
		}
		rows, err := f.q.rows("select tool_call_json, content_json from ai_messages where conversation_id=? and role='TOOL'", c["id"])
		if err != nil || len(rows) != 2 {
			t.Fatalf("expected two receipts: %v", err)
		}
		kinds := map[string]bool{}
		for _, row := range rows {
			meta, _ := parseObject(row["tool_call_json"])
			content, _ := parseObject(row["content_json"])
			receipt, _ := parseObject(content["text"])
			if meta["State"] != "done" {
				t.Fatal("unfinished receipt")
			}
			kinds[field(receipt, "type")] = true
		}
		if !kinds["PROJECT_GRAPH"] || !kinds[""] {
			t.Fatal("expected one draft and one input error")
		}
		var count int
		if err := f.q.row("select count(*) from project_artifact_definitions").Scan(&count); err != nil || count != 0 {
			t.Fatal("unexpected registered artifact", err)
		}
	})
}

func TestAgentDraftResourceHints(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "OPERATOR"}
		project, id := uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", project)
		turn := chatTurn{project: project, route: modelRoute{redactions: []string{"fixture-only-key"}}}
		for key, value := range map[string]any{
			"serviceId": id, "environmentSetIds": []any{id}, "artifactIds": []any{id},
			"installCommand": "", "deployCommand": true, "repositoryId": "private-marker",
		} {
			input := object{"projectId": project, "name": "demo", "buildCommand": "make", key: value}
			_, err := turn.graphSuggestion(f.q, input, nil)
			var hint draftInputHint
			if !errors.As(err, &hint) || !strings.Contains(hint.Error(), key) || strings.Contains(hint.Error(), id) || strings.Contains(hint.Error(), "private-marker") {
				t.Errorf("%s: missing safe input hint", key)
			}
		}
		// Human adoption must continue to reject a stale selection.
		_, err := f.q.agentGraphGrant(project, ownedConversation{project: project}, object{"artifactIds": []any{id}}, nil)
		var failure *problem
		if !errors.As(err, &failure) || failure.status != http.StatusConflict {
			t.Errorf("missing artifact must still block adoption, got %v", err)
		}
		_, err = turn.graphSuggestion(f.q, object{"projectId": uuid.NewString(), "name": "demo", "buildCommand": "make", "artifactIds": []any{id}}, nil)
		if !errors.As(err, &failure) || failure.status != http.StatusForbidden {
			t.Errorf("wrong project must still be rejected, got %v", err)
		}
	})
}
