package control

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func TestAgentFlowToolScope(t *testing.T) {
	turn := &chatTurn{mode: "CONFIRM"}
	turn.scope.Role = "ADMIN"
	if _, ok := turn.tools(); !ok[agentFlowTool] {
		t.Fatal("missing approval tool")
	}
	turn.mode = "READ_ONLY"
	if _, ok := turn.tools(); ok[agentFlowTool] {
		t.Fatal("read-only approval tool")
	}
	turn.mode = "FULL_CONTROL"
	turn.scope.Role = "VIEWER"
	if _, ok := turn.tools(); ok[agentFlowTool] {
		t.Fatal("viewer approval tool")
	}
	turn.scope.Role = "OPERATOR"
	turn.page = object{"kind": "COMMAND_TARGETS"}
	if _, ok := turn.tools(); ok[agentFlowTool] {
		t.Fatal("wrong page")
	}
	project := uuid.NewString()
	r := agentFlowReview{c: ownedConversation{project: project, mode: "CONFIRM"}}
	for _, bad := range []object{
		{"projectId": uuid.NewString(), "flowId": "start", "version": float64(1)},
		{"projectId": project, "flowId": "start", "version": float64(1), "serverIds": []string{uuid.NewString()}},
		{"projectId": project, "flowId": "start", "version": float64(1), "parameters": object{"SECRET": "value"}},
		{"projectId": project, "flowId": "start", "version": float64(1), "parameters": nil},
		{"projectId": project, "flowId": "start", "version": 1.2},
	} {
		if err := r.parse(&graphStart{}, bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

func TestAgentFlowApproval(t *testing.T) {
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, testAgentFlowApproval)
}

func testAgentFlowApproval(t *testing.T, driver, loc string) {
	f := setupChat(t, driver, loc)
	q := f.q
	q.token = f.token
	q.api.GraphRunner = graphadvance.New(q.api.Database)
	project, server, credential := uuid.NewString(), uuid.NewString(), uuid.NewString()
	f.post(t, "providers", object{"name": "provider", "model": "fixture", "baseUrl": "https://example.test/v1", "apiKey": "agent-key-test", "enabled": true, "timeoutSeconds": 10}, 201)
	f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'project','agent-flow','u',1,1)", project)
	f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'ssh','SSH_PASSWORD','x','private-nonce','x','u',0,0)", credential)
	f.put(t, "insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'server','127.0.0.1','fixture',?,?,0,0)", server, credential, strings.Repeat("a", 64))
	flow, err := parseObject(`{"id":"start","name":"Release","model":"FLOW_V2","nodes":[
		{"id":"start","name":"Start","type":"START","start":{"execution":{"serverId":"` + server + `"},"environmentEntries":[{"kind":"VARIABLE","key":"REF","value":"private-variable"}]}},
		{"id":"log","name":"Report","type":"LOG","message":"private-message"},
		{"id":"end","name":"Finish","type":"END"}
	],"edges":[{"from":"start","to":"log"},{"from":"log","to":"end"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	canvas := selectFields(flow, "model", "nodes", "edges")
	canvas["endpoints"] = []any{object{"startId": "start", "endId": "end"}}
	def := encode(object{"canvas": canvas, "flows": []any{flow}})
	f.put(t, "insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,'{}',0,0)", project, project)
	f.put(t, "insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,1,1,?,0,'u')", uuid.NewString(), project, def)
	f.put(t, "update execution_graphs set published_version=1 where id=?", project)
	conversation := field(f.post(t, "conversations", object{"title": "approve", "mode": "CONFIRM"}, 201), "id")
	propose := func() string {
		t.Helper()
		turn, err := q.startChat(chatInput{conversation: conversation, text: "release", requestID: uuid.NewString()})
		if err != nil {
			t.Fatal(err)
		}
		call := agentToolCall{ID: "start"}
		call.Function.Name, call.Function.Arguments = agentFlowTool, encode(object{"projectId": project, "flowId": "start", "version": 1})
		reply, err := turn.dispatch(q, call)
		if err != nil || !strings.Contains(reply, "PENDING_CONFIRMATION") {
			t.Fatal(err, reply)
		}
		if duplicate, err := turn.dispatch(q, call); err != nil || duplicate != reply {
			t.Fatal("duplicate tool invocation", err)
		}
		if err = turn.close(q, turnComplete, "待审核"); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(encode(turn.proposal), "private-") || !strings.Contains(encode(turn.proposal), "Report") {
			t.Fatal("unsafe or incomplete preview", turn.proposal)
		}
		return "proposals/" + field(turn.proposal, "id")
	}
	count := func(query string, want int) {
		t.Helper()
		var got int
		if err := q.row("select count(*) from " + query).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: count %d, expected %d, err %v", query, got, want, err)
		}
	}
	p := propose()
	f.post(t, p+"/confirm", object{"version": 1}, 400)
	// An already prepared AI proposal cannot override an entry restriction.
	f.put(t, "update execution_graph_versions set definition_json=? where graph_id=?", strings.ReplaceAll(def, `"execution":`, `"allowedSources":["CRON"],"execution":`), project)
	f.post(t, p+"/confirm", object{}, 403)
	count("execution_flow_runs", 0)
	f.put(t, "update execution_graph_versions set definition_json=? where graph_id=?", def, project)
	f.put(t, "update credentials set nonce='rotated' where id=?", credential)
	f.post(t, p+"/confirm", object{}, 409)
	f.post(t, p+"/reject", object{}, 201)
	p = propose()
	f.put(t, "update execution_graph_versions set definition_json=? where graph_id=?", strings.ReplaceAll(def, "private-message", "changed-message"), project)
	f.post(t, p+"/confirm", object{}, 409)
	f.put(t, "update execution_graph_versions set definition_json=? where graph_id=?", def, project)
	f.put(t, "update execution_graphs set published_version=null where id=?", project)
	f.post(t, p+"/confirm", object{}, 409)
	f.put(t, "update execution_graphs set published_version=1 where id=?", project)
	if r := f.do("PATCH", "policies", object{"mode": "CONFIRM", "serverIds": []string{}}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	f.post(t, p+"/confirm", object{}, 403)
	f.post(t, p+"/reject", object{}, 201)
	if r := f.do("PATCH", "policies", object{"mode": "CONFIRM", "serverIds": []string{server}}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	p = propose()
	count("execution_flow_runs", 0)
	block, unblock := "create trigger block_flow_approval before insert on audit_logs when new.action='ai.proposal.confirm' begin select raise(abort,'fixture'); end", "drop trigger block_flow_approval"
	if driver == "postgres" {
		block, unblock = "alter table audit_logs add constraint block_flow_approval check (action<>'ai.proposal.confirm')", "alter table audit_logs drop constraint block_flow_approval"
	}
	f.put(t, block)
	f.post(t, p+"/confirm", object{}, 500)
	f.put(t, unblock)
	count("execution_flow_runs", 0)
	count("execution_node_runs", 0)
	count("ai_action_proposals where status='PENDING'", 1)
	results := make(chan *httptest.ResponseRecorder, 3)
	for range 3 {
		go func() { results <- f.do("POST", p+"/confirm", object{}) }()
	}
	var run string
	for range 3 {
		w := <-results
		var response struct{ Data object }
		if w.Code != 201 || strings.Contains(w.Body.String(), "private-") || json.Unmarshal(w.Body.Bytes(), &response) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		id := field(obj(response.Data["graphRun"]), "id")
		if id == "" || run != "" && id != run || at(response.Data, "proposal", "preview", "graphRun", "id") != id {
			t.Fatal("duplicate or missing run", response)
		}
		run = id
	}
	count("execution_flow_runs where status='QUEUED'", 1)
	count("execution_node_runs", 3)
	count("ai_action_proposals where status='APPROVED'", 1)
	count("audit_logs where action='ai.proposal.confirm'", 1)
	count("ai_messages where role='TOOL' and content_json like '%GRAPH_RUN_CREATED%'", 1)
	q.user.ID = "u"
	if err := q.noPendingProposal(conversation); err == nil {
		t.Fatal("allowed another action before graph settled")
	}
	if err = q.api.GraphRunner.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	count("execution_flow_runs where status='SUCCESS'", 1)
	if err := q.noPendingProposal(conversation); err != nil {
		t.Fatal(err)
	}
	if at(f.post(t, p+"/confirm", object{}, 201), "graphRun", "id") != run {
		t.Fatal("lost receipt")
	}

	// A fact-based proposal spans multiple transactions. Keep the pins
	// request-local and repeat AI authorization across the SSH handshake.
	var calls atomic.Int32
	var changed atomic.Bool
	remote := runtimeLogFixture{unitAction: func(ch ssh.Channel, cmd string) bool {
		calls.Add(1)
		if !strings.Contains(cmd, "/etc/os-release") {
			t.Error("unexpected command")
		}
		os := "debian"
		if changed.Load() {
			os = "rocky"
		}
		fmt.Fprintf(ch, "os=%s\nprobeComplete=1\n", os)
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
		return true
	}}
	port, fp := remote.start(t)
	key, err := q.api.Vault.Seal(map[string]string{"password": "private-host"})
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, "update credentials set ciphertext=?,nonce=?,auth_tag=? where id=?", key.Ciphertext, key.Nonce, key.Tag, credential)
	f.put(t, "update servers set port=?,host_key_fingerprint=? where id=?", port, fp, server)
	targets, err := q.sshTargets([]string{server})
	if err != nil {
		t.Fatal(err)
	}
	target, err := parseObject(encode(targets[0]))
	if err != nil {
		t.Fatal(err)
	}
	checks := 0
	blocked := q.graphFactTarget(graphStart{resourceGuard: func(*request) error {
		checks++
		if checks > 1 {
			return agentFlowDrift()
		}
		return nil
	}}, server, graphFactRequest{target: target})
	if blocked.err == nil || checks != 2 || calls.Load() != 0 {
		t.Fatal("probe continued after guard revocation", checks, blocked.err)
	}

	nodes := items(flow["nodes"])
	flow["nodes"] = []any{nodes[0], object{"id": "os", "name": "OS", "type": "CONDITION", "condition": object{"targetFact": "OS", "value": "debian"}}, nodes[1], nodes[2]}
	flow["edges"] = []any{object{"from": "start", "to": "os"}, object{"from": "os", "to": "log", "when": "TRUE"}, object{"from": "os", "to": "end", "when": "FALSE"}, object{"from": "log", "to": "end"}}
	canvas["nodes"], canvas["edges"] = flow["nodes"], flow["edges"]
	f.put(t, "update execution_graph_versions set definition_json=? where graph_id=?", encode(object{"canvas": canvas, "flows": []any{flow}}), project)
	p = propose()
	changed.Store(true)
	f.post(t, p+"/confirm", object{}, 409)
	count("execution_flow_runs", 1)
	changed.Store(false)
	accepted := f.post(t, p+"/confirm", object{}, 201)
	if at(accepted, "graphRun", "id") == nil || calls.Load() != 3 {
		t.Fatal("missing approved run or probe", calls.Load())
	}
	if at(f.post(t, p+"/confirm", object{}, 201), "graphRun", "id") != at(accepted, "graphRun", "id") || calls.Load() != 3 {
		t.Fatal("replay probed again")
	}
	count("execution_flow_runs", 2)
}
