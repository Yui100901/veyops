package control

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type chatFixture struct {
	q      *request
	router http.Handler
	token  string
}

func setupChat(t *testing.T, driver, loc string) *chatFixture {
	t.Helper()
	db, err := store.Open(t.Context(), driver, loc, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err = db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	api := New(db, false)
	api.Vault, err = secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.Register(router, map[string]bool{"agent-providers": true, "agent-policies": true, "agent-chat": true}, "test")
	f := &chatFixture{q: api.recoveryRequest(t.Context()), router: router, token: randomHex(32)}
	f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at) values('u','fixture','x','ADMIN',1,1)")
	f.put(t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,1)", tokenHash(f.token), now()+300000)
	return f
}
func (f *chatFixture) put(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.q.exec(sql, args...); err != nil {
		t.Fatal(err)
	}
}
func (f *chatFixture) do(method, path string, body object) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, prefix+"ai/"+path, strings.NewReader(encode(body)))
	req.AddCookie(&http.Cookie{Name: "veyops_session", Value: f.token})
	res := httptest.NewRecorder()
	f.router.ServeHTTP(res, req)
	return res
}
func (f *chatFixture) post(t *testing.T, path string, body object, status int) object {
	t.Helper()
	w := f.do("POST", path, body)
	if w.Code != status {
		t.Fatalf("%s got %d want %d: %s", path, w.Code, status, w.Body.String())
	}
	var result struct{ Data object }
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result.Data
}
func (f *chatFixture) messageState(t *testing.T, id string) string {
	t.Helper()
	var state string
	if err := f.q.row("select coalesce(tool_call_json,'') from ai_messages where id=?", id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestAgentChatValidation(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		for _, b := range []object{
			{"message": " "}, {"message": "a", "grant": true}, {"message": "a", "runId": "replay"}, {"message": "a", "conversationId": uuid.NewString(), "runId": "!!!"},
			{"message": "a", "context": object{"kind": "SERVICE", "serviceId": uuid.NewString(), "taskId": uuid.NewString()}},
			{"message": "a", "context": object{"kind": "COMMAND_TARGETS", "serverIds": []string{}}},
			{"message": "a", "context": object{"kind": "REPOSITORY", "repositoryId": uuid.NewString(), "commitSha": "invalid"}},
		} {
			f.post(t, "chat", b, 400)
		}
		t.Setenv("VEYOPS_AI_AGENT_ENABLED", "false")
		f.post(t, "chat", object{"message": "hello"}, 503)
		if w := f.do("GET", "conversations", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "[]") {
			t.Fatal(w.Code, w.Body.String())
		}
	})
}

func TestAgentChat(t *testing.T) {
	entry := os.Getenv("VEYOPS_TEST_AGENT_ENTRY")
	if entry == "" {
		t.Skip("set VEYOPS_TEST_AGENT_ENTRY to the compiled optional Agent")
	}
	t.Setenv("VEYOPS_AI_AGENT_ENTRY", entry)
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, testAgentChat)
}

func testAgentChat(t *testing.T, driver, loc string) {
	f := setupChat(t, driver, loc)
	visible, hidden, repo, other := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for id, name := range map[string]string{visible: "allowed-project", hidden: "denied-project"} {
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,?,?,'u',1,1)", id, name, name)
	}
	for id, name := range map[string]string{repo: "allowed-repo", other: "denied-repo"} {
		f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,?,?,1,1)", id, visible, name, "https://example.test/not-for-model/"+name)
	}
	const key = "agent-only-key-test"
	var count atomic.Int32
	waiting := make(chan struct{})
	release := make(chan struct{})
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, e := io.ReadAll(r.Body)
		if e != nil || r.Header.Get("Authorization") != "Bearer "+key || r.URL.Path != "/v1/chat/completions" {
			t.Error("bad model request", e)
			w.WriteHeader(400)
			return
		}
		for _, secret := range []string{key, "not-for-model", "denied-repo", "denied-project", "fixture-password", "execute_command"} {
			if strings.Contains(string(body), secret) {
				t.Errorf("exposed restricted model input: %s", secret)
				w.WriteHeader(400)
				return
			}
		}
		tool := func(name, args string) object {
			return object{"id": "idempotent-read", "type": "function", "function": object{"name": name, "arguments": args}}
		}
		message := object{}
		switch count.Add(1) {
		case 1:
			if !strings.Contains(string(body), "allowed-repo") {
				t.Error("missing attachment")
			}
			read := tool("get_project", encode(object{"projectId": visible}))
			message = object{"content": nil, "tool_calls": []object{read, read}}
		case 2:
			if !strings.Contains(string(body), "defaultBranch") {
				t.Error("missing project tool output")
			}
			message["content"] = "project read " + key
		case 3:
			w.WriteHeader(502)
			return
		case 4:
			message["content"] = "retry ok"
		case 5:
			message["tool_calls"] = []object{tool("list_projects", "{}")}
		case 6:
			if !strings.Contains(string(body), "allowed-project") {
				t.Error("missing allowed project")
			}
			w.WriteHeader(503)
			return
		case 7:
			close(waiting)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			message["content"] = "late-provider-reply"
		case 8:
			message["tool_calls"] = []object{tool("execute_command", "{}")}
		default:
			t.Error("duplicate model call")
			w.WriteHeader(503)
			return
		}
		_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": message}}})
	}))
	defer model.Close()
	f.post(t, "providers", object{"name": "provider", "model": "fixture", "baseUrl": model.URL + "/v1", "apiKey": key, "enabled": true, "timeoutSeconds": 10}, 201)
	scope := object{"mode": "CONFIRM", "projectIds": []string{visible}, "repositoryIds": []string{repo}}
	if r := f.do("PATCH", "policies", scope); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	c := f.post(t, "conversations", object{"title": "check", "resources": []object{{"kind": "REPOSITORY", "id": repo, "projectId": visible}}}, 201)
	id := field(c, "id")
	request := func(run string) object {
		return object{"message": "input password=fixture-password " + key, "conversationId": id, "runId": run}
	}
	run := func(k string) string { return "turn-" + selectionHash([]string{id, k}) }
	answer := f.post(t, "chat", request("first"), 201)
	if answer["message"] != "project read [REDACTED]" || answer["runId"] != run("first") || f.messageState(t, run("first")) != turnComplete {
		t.Fatal(answer)
	}
	f.post(t, "chat", request("first"), 201)
	f.post(t, "chat", object{"message": "other", "conversationId": id, "runId": "first"}, 409)
	f.post(t, "chat", request("retry"), 502)
	if f.messageState(t, run("retry")) != turnFailed {
		t.Fatal("model failure not retryable")
	}
	f.post(t, "chat", request("retry"), 201)
	f.post(t, "chat", request("interrupted"), 502)
	if f.messageState(t, run("interrupted")) != turnInterrupted {
		t.Fatal("tool replay could be retried")
	}
	f.post(t, "chat", request("interrupted"), 201)
	late := make(chan *httptest.ResponseRecorder, 1)
	go func() { late <- f.do("POST", "chat", request("late")) }()
	select {
	case <-waiting:
	case r := <-late:
		t.Fatal(r.Code, r.Body.String())
	}
	busy := f.do("POST", "chat", request("busy"))
	inFlight := f.do("POST", "chat", request("late"))
	change := f.do("PATCH", "policies", object{"mode": "READ_ONLY", "projectIds": []string{visible}, "repositoryIds": []string{repo}})
	close(release)
	if r := <-late; r.Code != 409 || change.Code != 200 || busy.Code != 409 || inFlight.Code != 201 {
		t.Fatal("policy or lease changed", r.Code, r.Body.String(), change.Code, busy.Code, inFlight.Code)
	}
	f.post(t, "chat", request("unoffered"), 403)
	if r := f.do("GET", "conversations/"+id+"/messages", nil); r.Code != 200 || !strings.Contains(r.Body.String(), revokedHistory) {
		t.Fatal("prior history not protected after policy change", r.Code, r.Body.String())
	}
	var n int
	if err := f.q.row("select count(*) from ai_messages where role='TOOL'").Scan(&n); err != nil || n != 2 || count.Load() != 8 {
		t.Fatal("tool redelivery", err, n, count.Load())
	}
	for _, v := range []string{key, "late-provider-reply", "fixture-password", "denied-repo", "denied-project"} {
		if err := f.q.row("select count(*) from ai_messages where content_json like ? or tool_call_json like ?", "%"+v+"%", "%"+v+"%").Scan(&n); err != nil || n != 0 {
			t.Fatal("sensitive data persisted", n, err)
		}
	}
	f.put(t, "update ai_permission_policies set scope_json='{}'")
	f.put(t, "update repositories set archived_at=10 where id=?", repo)
	f.post(t, "chat", request("deleted-resource"), 404)
	if err := f.q.row("select count(*) from system_settings where key=?", "ai:chat:"+id).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
