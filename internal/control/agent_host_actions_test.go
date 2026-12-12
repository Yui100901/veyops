package control

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func TestAgentHostApprovals(t *testing.T) {
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, testAgentHostApprovals)
}

func testAgentHostApprovals(t *testing.T, driver, location string) {
	images := setupImageHTTP(t, driver, location)
	q := images.q
	q.token = images.token
	router := chi.NewRouter()
	q.api.Register(router, map[string]bool{"agent-providers": true, "agent-policies": true, "agent-chat": true}, "test")
	f := chatFixture{q: q, router: router, token: images.token}
	f.put(t, "update users set role='ADMIN'")
	if err := q.api.SeedPlans(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.post(t, "providers", object{"name": "provider", "model": "fixture", "baseUrl": "https://model.invalid/v1", "apiKey": "agent-only-key-test", "enabled": true, "timeoutSeconds": 10}, 201)
	c := f.post(t, "conversations", object{"title": "approve", "mode": "CONFIRM"}, 201)
	conversation := field(c, "id")
	f.put(t, "update users set role='OPERATOR'")
	propose := func(name string, args object) string {
		t.Helper()
		turn, err := q.startChat(chatInput{conversation: conversation, text: "请创建提案", requestID: uuid.NewString()})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := turn.tools(); !ok[name] {
			t.Fatal("missing schema", name)
		}
		call := agentToolCall{ID: "call", Type: "function"}
		call.Function.Name, call.Function.Arguments = name, encode(args)
		first, err := turn.dispatch(q, call)
		if err != nil || !strings.Contains(first, "PENDING_CONFIRMATION") || turn.proposal["actionType"] != name {
			t.Fatal("proposal", first, err)
		}
		if next, err := turn.dispatch(q, call); err != nil || next != first {
			t.Fatal("duplicate dispatch", next, err)
		}
		if strings.Contains(encode(turn.proposal), "private-") || strings.Contains(encode(turn.proposal), "credential") {
			t.Fatal("exposed credentials")
		}
		if err := turn.close(q, turnComplete, "等待确认"); err != nil {
			t.Fatal(err)
		}
		return "proposals/" + field(turn.proposal, "id")
	}
	check := func(task string, want bool) {
		t.Helper()
		_, err := q.jobTransaction(func() (any, error) {
			var raw string
			if err := q.row("update tasks set status='RUNNING' where id=? returning payload_json", task).Scan(&raw); err != nil {
				return nil, err
			}
			return nil, q.api.CheckAgentAction(t.Context(), q.tx, task, []byte(raw))
		})
		if (err == nil) != want {
			t.Fatalf("worker authorization expected %v, got %v", want, err)
		}
	}

	targets := []string{images.dest}
	selected := []object{{"serverId": images.server, "imageId": images.id, "reference": "shop:v1"}}
	pull := object{"operation": "PULL", "targetServerIds": targets, "references": []string{"example.org/shop:v1"}, "registryId": images.registry}
	for _, input := range []object{
		pull,
		{"operation": "MIGRATE", "images": selected, "targetServerIds": targets},
		{"operation": "EXPORT", "images": selected, "destination": "SERVER_DIRECTORY", "targetServerIds": targets, "directory": "/srv/exports"},
		{"operation": "DELETE", "images": selected},
	} {
		path := propose(agentImageTool, input)
		if input["operation"] == "DELETE" {
			images.changed.Store(true)
			f.post(t, path+"/confirm", object{}, 409)
			images.changed.Store(false)
			images.busy.Store(true)
			f.post(t, path+"/confirm", object{}, 409)
			images.busy.Store(false)
		}
		if input["operation"] == "PULL" {
			f.put(t, "update registries set name='replaced'")
			f.post(t, path+"/confirm", object{}, 409)
			f.put(t, "update registries set name='registry'")
			images.replaced.Store(true)
			f.post(t, path+"/confirm", object{}, 409)
			images.replaced.Store(false)
		}
		reply := f.post(t, path+"/confirm", object{}, 201)
		task := field(obj(reply["task"]), "id")
		n := images.probes.Load()
		if task == "" || at(reply, "task", "type") != "IMAGE_OPERATION" || at(f.post(t, path+"/confirm", object{}, 201), "task", "id") != task || images.probes.Load() != n {
			t.Fatal("image approval replay", reply)
		}
		check(task, true)
		if input["operation"] == "DELETE" {
			// Keep the submitting user, lease, target and SSH identity valid.
			// Only the AI permission changes during the inventory refresh.
			job := &taskworker.Job{ID: task, Owner: "fixture", Attempt: 1, AgentAction: true}
			var raw string
			if err := q.row("update tasks set lease_owner=?,attempt_count=?,lease_expires_at=? where id=? returning payload_json", job.Owner, job.Attempt, now()+60000, task).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			job.Raw = []byte(raw)
			hosts, err := q.sshTargets([]string{images.server})
			if err != nil {
				t.Fatal(err)
			}
			guard := func(want bool) {
				t.Helper()
				_, err := q.jobTransaction(func() (any, error) { return nil, q.imageJobAccess(job, hosts...) })
				if (err == nil) != want {
					t.Fatalf("locked deletion permission expected %v, got %v", want, err)
				}
			}
			guard(true)
			f.put(t, "update ai_conversations set permission_mode='READ_ONLY' where id=?", conversation)
			guard(false)
			f.put(t, "update ai_conversations set permission_mode='CONFIRM' where id=?", conversation)
			guard(true)
		}
		f.put(t, "update users set role='VIEWER'")
		check(task, false)
		f.put(t, "update users set role='OPERATOR'")
		f.put(t, "update tasks set payload_json='{}' where id=?", task)
		check(task, false)
	}
	var probes atomic.Int32
	var ready atomic.Bool
	sshServer := runtimeLogFixture{unitAction: func(ch ssh.Channel, command string) bool {
		if command != agentInspectionScript {
			t.Error("unexpected SSH write", command)
		}
		probes.Add(1)
		io.WriteString(ch, "os=debian\nuid=0\napt-get=available\nnode=available\nprobeComplete=1\n")
		if !ready.Load() {
			io.WriteString(ch, "npm=available\n")
		}
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
		return true
	}}
	port, fp := sshServer.forwardEngine(t, httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("API-Version", "1.48")
		if r.Method != "GET" && r.Method != "HEAD" {
			t.Error("unexpected Docker write")
		}
		if strings.HasSuffix(r.URL.Path, "/info") {
			fmt.Fprint(w, `{"ID":"test-engine"}`)
		} else {
			fmt.Fprint(w, "OK")
		}
	})))
	f.put(t, "update servers set port=?,host_key_fingerprint=? where id=?", port, fp, images.dest)
	args := object{"component": "node", "serverIds": targets}
	path := propose(agentComponentTool, args)
	if probes.Load() != 0 {
		t.Fatal("unexpected SSH before approval")
	}
	f.post(t, path+"/confirm", object{}, 409)
	ready.Store(true)
	reply := f.post(t, path+"/confirm", object{}, 201)
	task := field(obj(reply["task"]), "id")
	if at(reply, "task", "type") != "OPERATION_PLAN" || task == "" || at(f.post(t, path+"/confirm", object{}, 201), "task", "id") != task || probes.Load() != 2 {
		t.Fatal("component approval", reply)
	}
	check(task, true)
	f.put(t, "update servers set username='rotated' where id=?", images.dest)
	check(task, false)
	f.put(t, "update servers set username='ops' where id=?", images.dest)
	check(task, true)
	f.put(t, "update operation_plan_versions set definition_json='{}' where plan_id=?", failurePlans["node"])
	check(task, false)
}

func TestAgentHostActionScope(t *testing.T) {
	server, other := uuid.NewString(), uuid.NewString()
	page := object{"kind": "COMMAND_TARGETS", "serverIds": []any{server}}
	c := ownedConversation{mode: "CONFIRM", page: page}
	q := request{user: User{Role: "OPERATOR"}}
	scopes := map[string]proposalScope{"": {mode: "CONFIRM", conversationScope: conversationScope{DeniedActions: []string{agentComponentTool}}}}
	for _, v := range []struct {
		name string
		args object
	}{
		{agentComponentTool, object{"component": "node", "serverIds": []any{server}}},
		{agentComponentTool, object{"component": "node", "serverIds": []any{server}, "command": "untrusted"}},
		{agentImageTool, object{"operation": "PUSH"}},
		{agentImageTool, object{"operation": "PULL", "references": []any{"a:v1", "b:v2"}, "targetServerIds": []any{server}}},
		{agentImageTool, object{"operation": "PULL", "references": []any{"a:v1"}, "targetServerIds": []any{other}}},
		{agentImageTool, object{"operation": "MIGRATE", "images": []any{object{"serverId": other, "imageId": "sha256:" + strings.Repeat("a", 64)}}, "targetServerIds": []any{server}}},
	} {
		if _, err := q.prepareAgentTask("conversation", c, scopes, v.name, v.args); err == nil {
			t.Fatal("accepted unsafe action", v)
		}
	}
	for _, turn := range []chatTurn{{mode: "READ_ONLY"}, {mode: "CONFIRM", page: object{"kind": "TASK"}}} {
		if _, tools := turn.tools(); tools[agentComponentTool] || tools[agentImageTool] {
			t.Fatal("exposed write tools", turn.mode)
		}
	}
}
