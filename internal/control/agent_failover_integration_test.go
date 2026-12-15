package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAgentModelFailover(t *testing.T) {
	entry := os.Getenv("VEYOPS_TEST_AGENT_ENTRY")
	if entry == "" {
		t.Skip("set VEYOPS_TEST_AGENT_ENTRY to the compiled optional Agent")
	}
	t.Setenv("VEYOPS_AI_AGENT_ENTRY", entry)
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, testAgentModelFailover)
}

func testAgentModelFailover(t *testing.T, driver, loc string) {
	f := setupChat(t, driver, loc)
	project := uuid.NewString()
	f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'original-project','visible','u',1,1)", project)
	const (
		primary = iota
		backup
		last
	)
	models := []string{"primary", "backup", "last"}
	// Plain values exercise redaction of every active credential independently
	// of the generic sk-* and password patterns.
	keys := []string{"fixture-first-private", "fixture-second-private", "fixture-third-private"}
	const diagnostic = "private-provider-diagnostic"
	secrets := append([]string{diagnostic}, keys...)
	type step struct {
		provider int
		reply    string
	}
	for _, tc := range []struct {
		name   string
		steps  []step
		status int
		tools  int
	}{
		{"ordered", []step{{primary, "throttled"}, {backup, "payment"}, {last, "answer"}}, 201, 0},
		{"quota_in_success_body", []step{{primary, "quota"}, {backup, "answer"}}, 201, 0},
		{"timeout", []step{{primary, "timeout"}, {backup, "answer"}}, 201, 0},
		{"connection_closed", []step{{primary, "disconnect"}, {backup, "answer"}}, 201, 0},
		{"reuse_tool_receipt", []step{{primary, "read"}, {primary, "after_read"}, {backup, "read"}, {backup, "answer"}}, 201, 1},
		{"invalid_request", []step{{primary, "bad_request"}}, 502, 0},
		{"filtered_call", []step{{primary, "filtered"}}, 502, 0},
		{"conflicting_response", []step{{primary, "conflicting"}}, 502, 0},
		{"policy_refusal", []step{{primary, "policy"}}, 502, 0},
		{"exhausted", []step{{primary, "payment"}, {backup, "disconnect"}, {last, "throttled"}}, 502, 0},
		{"changed_backup", []step{{primary, "reconfigure"}}, 409, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := tc.steps
			if tc.status == 201 {
				// Provider choice lasts one user turn, not the entire conversation.
				steps = append(steps, step{primary, "new_turn"})
			}
			var calls atomic.Int32
			var backupID atomic.Value
			noSecrets := func(data string) {
				t.Helper()
				for _, secret := range secrets {
					if strings.Contains(data, secret) {
						t.Error("model credential or upstream diagnostic disclosed")
					}
				}
			}
			// Separate origins catch accidental reuse of an endpoint, model name
			// or authorization header. Record the order across all three origins.
			for i, model := range models {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					n := int(calls.Add(1)) - 1
					if n >= len(steps) || steps[n].provider != i {
						t.Errorf("unexpected request %d to %s", n+1, model)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					var input struct {
						Model    string
						Messages []object
						Tools    []object
					}
					body, err := io.ReadAll(r.Body)
					auth := r.Header.Values("Authorization")
					if r.Method != http.MethodPost || r.URL.RequestURI() != "/v1/chat/completions" ||
						len(auth) != 1 || auth[0] != "Bearer "+keys[i] || err != nil || json.Unmarshal(body, &input) != nil ||
						input.Model != model || len(input.Messages) == 0 || len(input.Tools) == 0 {
						t.Errorf("invalid model request %d to %s", n+1, model)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					noSecrets(string(body))
					if !strings.Contains(encode(input.Messages), "failover-question") {
						t.Error("missing original user message")
					}
					if tc.tools > 0 && n > 0 && n < len(tc.steps) {
						// The project is renamed immediately after its first read.
						// Even a repeated tool call from the backup must return
						// the exact receipt observed by the primary.
						if len(input.Messages) < 2 {
							t.Error("missing tool call")
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						prev := input.Messages[len(input.Messages)-2]
						paired := items(prev["tool_calls"])
						if prev["role"] != "assistant" || len(paired) != 1 || field(obj(paired[0]), "id") != "same-read" {
							t.Error("lost tool call pairing")
						}
						msg := input.Messages[len(input.Messages)-1]
						content := field(msg, "content")
						if msg["role"] != "tool" || msg["tool_call_id"] != "same-read" || !strings.Contains(content, "original-project") || strings.Contains(content, "renamed-project") {
							t.Errorf("missing or re-executed tool result on request %d", n+1)
						}
					}
					w.Header().Set("Content-Type", "application/json")
					reply := func(message object) {
						_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": message}}})
					}
					failure := func(status int, code string) {
						w.WriteHeader(status)
						_ = json.NewEncoder(w).Encode(object{"error": object{"code": code, "message": diagnostic + " " + keys[i]}})
					}
					switch steps[n].reply {
					case "new_turn":
						reply(object{"content": "primary-restored"})
					case "read":
						read := object{"id": "same-read", "type": "function", "function": object{"name": "list_projects", "arguments": "{}"}}
						reply(object{"content": nil, "tool_calls": []object{read}})
					case "after_read":
						if _, err := f.q.exec("update projects set name='renamed-project' where id=?", project); err != nil {
							t.Error(err)
						}
						failure(http.StatusTooManyRequests, "rate_limit_exceeded")
					case "answer":
						reply(object{"content": "confirmed-" + model + " " + keys[i]})
					case "timeout":
						select {
						case <-r.Context().Done():
						case <-time.After(10 * time.Second):
							t.Error("request was not canceled on model timeout")
						}
						return
					case "disconnect":
						// Close the HTTP/1 connection before any headers arrive.
						panic(http.ErrAbortHandler)
					case "throttled":
						failure(http.StatusTooManyRequests, "rate_limit_exceeded")
					case "payment":
						w.WriteHeader(http.StatusPaymentRequired)
						_ = json.NewEncoder(w).Encode(object{"error": object{"type": "invalid_request_error", "message": "Insufficient Balance"}})
					case "quota":
						failure(http.StatusOK, "insufficient_quota")
					case "bad_request":
						w.WriteHeader(http.StatusBadRequest)
						_ = json.NewEncoder(w).Encode(object{"error": object{"code": "invalid_request_error", "message": "invalid parameter 额度不足"}})
					case "filtered", "conflicting":
						call := object{"id": "forbidden", "type": "function", "function": object{"name": "list_projects", "arguments": "{}"}}
						choice := object{"message": object{"tool_calls": []object{call}}}
						body := object{"choices": []object{choice}}
						if steps[n].reply == "filtered" {
							choice["finish_reason"] = "content_filter"
						} else {
							body["error"] = object{"code": "content_policy_violation"}
						}
						_ = json.NewEncoder(w).Encode(body)
					case "policy":
						failure(http.StatusTooManyRequests, "content_policy_violation")
					case "reconfigure":
						change := f.do("PATCH", "providers/"+backupID.Load().(string), object{"model": "replacement"})
						if change.Code != http.StatusOK {
							t.Errorf("provider change returned %d", change.Code)
						}
						failure(http.StatusTooManyRequests, "rate_limit_exceeded")
					default:
						t.Error("invalid fixture step")
					}
				}))
				t.Cleanup(server.Close)
				p := f.post(t, "providers", object{"name": model, "model": model, "baseUrl": server.URL + "/v1", "apiKey": keys[i], "enabled": true, "timeoutSeconds": 5}, 201)
				noSecrets(encode(p))
				id := field(p, "id")
				if i == backup {
					backupID.Store(id)
				}
				t.Cleanup(func() {
					if w := f.do("DELETE", "providers/"+id, nil); w.Code != 200 {
						t.Errorf("provider cleanup returned %d", w.Code)
					}
				})
			}
			c := f.post(t, "conversations", object{"title": tc.name}, 201)
			id := field(c, "id")
			req := object{"conversationId": id, "runId": tc.name, "message": "failover-question " + strings.Join(keys, " ")}
			w := f.do("POST", "chat", req)
			noSecrets(w.Body.String())
			if w.Code != tc.status {
				t.Fatalf("chat status %d, want %d after %d attempts", w.Code, tc.status, calls.Load())
			}
			state := turnFailed
			if tc.status == 201 {
				state = turnComplete
				var answer struct{ Data object }
				expected := "confirmed-" + models[tc.steps[len(tc.steps)-1].provider]
				if json.Unmarshal(w.Body.Bytes(), &answer) != nil || !strings.Contains(field(answer.Data, "message"), expected) {
					t.Error("missing successful fallback answer")
				}
				noSecrets(encode(f.post(t, "chat", req, 201)))
				next := f.post(t, "chat", object{"conversationId": id, "runId": "next", "message": "failover-question next"}, 201)
				noSecrets(encode(next))
				if next["message"] != "primary-restored" {
					t.Error("new turn did not start on the primary model")
				}
			}
			if got := f.messageState(t, "turn-"+selectionHash([]string{id, tc.name})); got != state {
				t.Errorf("unexpected turn state %q", got)
			}
			var count int
			if err := f.q.row("select count(*) from ai_messages where conversation_id=? and role='TOOL'", id).Scan(&count); err != nil || count != tc.tools || int(calls.Load()) != len(steps) {
				t.Fatalf("got %d calls and %d receipts, want %d and %d: %v", calls.Load(), count, len(steps), tc.tools, err)
			}
			rows, err := f.q.rows("select content_json,tool_call_json from ai_messages where conversation_id=?", id)
			if err != nil {
				t.Fatal(err)
			}
			noSecrets(encode(rows))
			audits, err := f.q.rows(`select a.details_json from audit_logs a join ai_providers p on p.id=a.resource_id where a.action='ai.provider.failover'`)
			if err != nil {
				t.Fatal(err)
			}
			noSecrets(encode(audits))
			// Every fixture advances through adjacent providers without gaps.
			if tc.status != 409 && len(audits) != tc.steps[len(tc.steps)-1].provider {
				t.Errorf("unexpected failover audit count %d", len(audits))
			}
		})
	}
}

func TestAgentDiagnosisFailover(t *testing.T) {
	entry := os.Getenv("VEYOPS_TEST_AGENT_ENTRY")
	if entry == "" {
		t.Skip("set VEYOPS_TEST_AGENT_ENTRY to the compiled optional Agent")
	}
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	t.Setenv("VEYOPS_AI_AGENT_ENTRY", entry)
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		project, service, env := seedFailureSettings(t, f)
		var primary, backup atomic.Int32
		unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			primary.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer unavailable.Close()
		healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			backup.Add(1)
			b, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(b), "MISSING_TOOL") || strings.Contains(string(b), "private-server") {
				t.Error("invalid diagnosis context")
			}
			// Escaped characters in nested JSON must be redacted after decoding.
			content := `{"summary":"检查构建程序 fixture-\u006bey","failedPhase":"BUILD"}`
			_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": object{"content": content}}}})
		}))
		defer healthy.Close()
		first := f.post(t, "providers", object{"name": "first", "model": "first", "baseUrl": unavailable.URL + "/v1", "apiKey": "unavailable-key", "enabled": true}, 201)
		f.post(t, "providers", object{"name": "backup", "model": "backup", "baseUrl": healthy.URL + "/v1", "apiKey": "fixture-key", "enabled": true}, 201)
		if w := f.do("POST", "providers/"+field(first, "id")+"/test", object{}); w.Code != 502 || primary.Load() != 1 || backup.Load() != 0 {
			t.Fatalf("probe returned %d with %d primary and %d backup calls", w.Code, primary.Load(), backup.Load())
		}
		sweep := f.q.api.AgentFailureSweep(func(context.Context, *sql.Tx) error { return nil })
		for i := range 2 {
			if i == 1 {
				f.put(t, "update credentials set status='DISABLED' where id=?", first["credentialId"])
			}
			id := seedFailureIncident(t, f, project, service, env, "PENDING")
			if err := sweep(t.Context(), now()); err != nil {
				t.Fatal(err)
			}
			var status, summary string
			err := f.q.row("select status,summary from ai_failure_incidents where task_id=?", id).Scan(&status, &summary)
			if err != nil || status != "ADVICE" || summary != "检查构建程序 [REDACTED]" || primary.Load() != 2 || backup.Load() != int32(i+1) {
				t.Fatalf("diagnosis %d: status %s, summary valid %v, calls %d/%d, err %v", i, status, summary == "检查构建程序 [REDACTED]", primary.Load(), backup.Load(), err)
			}
		}
	})
}
