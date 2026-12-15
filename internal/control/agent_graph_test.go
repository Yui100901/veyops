package control

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/google/uuid"
)

func TestAgentChatGraph(t *testing.T) {
	entry := os.Getenv("VEYOPS_TEST_AGENT_ENTRY")
	if entry == "" {
		t.Skip("set VEYOPS_TEST_AGENT_ENTRY to the compiled optional Agent")
	}
	t.Setenv("VEYOPS_AI_AGENT_ENTRY", entry)
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, testAgentGraph)
}

func TestAgentGraphShell(t *testing.T) {
	if schema := encode(agentGraphSchema()); !strings.Contains(schema, "/bin/sh") || !strings.Contains(schema, "pipefail") {
		t.Error("missing shell guidance")
	}
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "OPERATOR"}
		project := uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", project)
		turn := chatTurn{project: project, route: modelRoute{redactions: []string{"fixture-only-key"}}}
		for field, command := range map[string]string{
			"installCommand": "set -euo pipefail\nnpm ci",
			"buildCommand":   "#!/bin/bash\r\n  # comment\r\n\r\n set -eu -o pipefail; make",
			"deployCommand":  "\n\tset -o\tpipefail  # strict mode\ntrue",
		} {
			args := object{"projectId": project, "name": "demo", field: command}
			if _, err := turn.graphSuggestion(f.q, args, nil); err == nil || !strings.Contains(err.Error(), "pipefail") {
				t.Errorf("expected a correction for %s, got %v", field, err)
			}
		}
		for _, command := range []string{
			"set -eu\nmake", "echo 'set -euo pipefail'", "# set -o pipefail\ntrue",
			"bash -c 'set -euo pipefail; true'", "if (set -o pipefail) 2>/dev/null; then set -o pipefail; fi\ntrue",
			"cat <<'END'\nset -euo pipefail\nEND",
		} {
			out, err := turn.graphSuggestion(f.q, object{"projectId": project, "name": "demo", "deployCommand": command}, nil)
			if err != nil {
				t.Errorf("valid command %q: %v", command, err)
				continue
			}
			nodes := items(at(out, "definition", "canvas", "nodes"))
			if len(nodes) != 3 || at(obj(nodes[1]), "shell", "command") != command {
				t.Errorf("command did not survive drafting: %q", command)
			}
		}
	})
}

func TestAgentArtifactVariableNames(t *testing.T) {
	schema := encode(agentGraphSchema())
	if !strings.Contains(schema, "VEYOPS_SERVICE_RUNTIME_NAME") || !strings.Contains(schema, "VEYOPS_ARTIFACT_TEAM_WEB_API") {
		t.Error("missing deployment variable guidance")
	}
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		project, id := uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?, 'web','web','u',1,1)", project)
		f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,created_at,updated_at) values(?,?,'API','team/web--api','DOCKER_IMAGE','private-note',1,1)", id, project)
		attachment, err := f.q.agentAttachment(object{"kind": "ARTIFACT_DEFINITION", "id": id})
		if err != nil {
			t.Fatal(err)
		}
		resources, err := (&chatTurn{}).projectTool(f.q, project, "list_project_resources", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, data := range []any{attachment, resources} {
			s := encode(data)
			if !strings.Contains(s, `"environmentVariable":"VEYOPS_ARTIFACT_TEAM_WEB_API"`) || strings.Contains(s, "private-note") {
				t.Errorf("unexpected artifact projection: %s", s)
			}
		}
	})
}

func testAgentGraph(t *testing.T, driver, loc string) {
	f := setupChat(t, driver, loc)
	project, repo, server, cred := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'store','store','u',1,1)", project)
	f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'store','https://example.test/private/store.git',1,1)", repo, project)
	f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'ssh','SSH_PASSWORD','x','private-nonce','x','u',0,0)", cred)
	f.put(t, "insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'build','fixture.invalid','ops',?,'fp',0,0)", server, cred)
	template, err := graphdraft.Template("MINIMAL_CI_CD", "DIRECTORY", "")
	if err != nil {
		t.Fatal(err)
	}
	def, err := graphdraft.Compile(obj(template["canvas"]), true)
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, "insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,?,0,0)", project, project, encode(def))
	args := object{"projectId": project, "name": "构建站点", "repositoryId": repo, "buildCommand": "npm run build", "deployCommand": "echo ready", "serverIds": []string{server},
		"triggers": []object{
			{"kind": "CRON", "name": "定时", "cron": "0 7 * * *"},
			{"kind": "WEBHOOK", "name": "推送", "webhookProtocol": "GITEA", "ref": "refs/heads/main"},
			{"kind": "CRON", "name": "轮询", "cronMode": "POLL", "cron": "*/10 * * * *", "ref": "refs/heads/main"},
			{"kind": "API", "name": "外部调用"},
		},
		"downstream":   []object{{"name": "部署副本", "artifactSlugs": []string{"web"}, "serverIds": []string{server}, "deployCommand": "test -d \"$VEYOPS_ARTIFACT_WEB\""}},
		"newService":   object{"name": "站点", "slug": "site", "serviceType": "STATIC_SITE", "port": 8080},
		"newArtifacts": []object{{"kind": "DIRECTORY", "name": "静态文件", "slug": "web", "relativePath": "store/dist"}}}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "private-nonce") || strings.Contains(string(b), "example.test/private") || !strings.Contains(string(b), draftGraphTool) {
			t.Error("missing schema or leaked connection data")
			w.WriteHeader(400)
			return
		}
		var input struct{ Messages []object }
		if err := json.Unmarshal(b, &input); err != nil {
			t.Error(err)
			return
		}
		last := input.Messages[len(input.Messages)-1]
		reply := object{"content": "已生成草稿，等待人工采用。"}
		if last["role"] != "tool" {
			tool := object{"id": "same-call", "type": "function", "function": object{"name": draftGraphTool, "arguments": encode(args)}}
			reply = object{"tool_calls": []object{tool, tool}}
		} else if !strings.Contains(field(last, "content"), "PROJECT_GRAPH") {
			t.Errorf("invalid tool result %v", last)
		}
		_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": reply}}})
	}))
	defer model.Close()
	f.post(t, "providers", object{"name": "provider", "model": "fixture", "baseUrl": model.URL + "/v1", "apiKey": "agent-only-key-test", "enabled": true, "timeoutSeconds": 10}, 201)
	conversation := field(f.post(t, "conversations", object{"title": "review", "mode": "READ_ONLY"}, 201), "id")
	f.post(t, "chat", object{"message": "起草站点构建", "conversationId": conversation, "runId": uuid.NewString()}, 201)
	var id, body string
	if err := f.q.row("select id,content_json from ai_messages where role='TOOL' and conversation_id=?", conversation).Scan(&id, &body); err != nil {
		t.Fatal(err)
	}
	count := func(query string, expected int) {
		t.Helper()
		var n int
		if err := f.q.row("select count(*) from " + query).Scan(&n); err != nil || n != expected {
			t.Fatalf("%s count %d, expected %d: %v", query, n, expected, err)
		}
	}
	count("ai_messages where role='TOOL'", 1)
	count("services", 0)
	count("project_artifact_definitions", 0)
	count("execution_graph_triggers", 0)
	content, _ := parseObject(body)
	receipt, _ := parseObject(content["text"])
	d := obj(receipt["definition"])
	if field(d, "startId") == "" || len(items(d["triggers"])) != 5 || len(items(at(d, "canvas", "endpoints"))) != 2 {
		t.Fatal(receipt)
	}
	positions := object{}
	for _, v := range items(at(d, "canvas", "nodes")) {
		positions[field(obj(v), "id")] = object{"x": 100 + len(positions)*240, "y": 800}
	}
	payload := object{"conversationId": conversation, "messageId": id, "expectedRevision": 1, "positions": positions, "addresses": []object{{"name": "站点", "url": "http://example.test:8080/"}}}
	post := func(pid string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", prefix+"projects/"+pid+"/execution-graph/ai-draft/apply", strings.NewReader(encode(payload)))
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: f.token})
		res := httptest.NewRecorder()
		f.router.ServeHTTP(res, req)
		return res
	}
	check := func(pid string, status int) {
		t.Helper()
		if r := post(pid); r.Code != status {
			t.Fatalf("got %d expected %d: %s", r.Code, status, r.Body.String())
		}
	}
	check(uuid.NewString(), 400)
	payload["canvas"] = object{}
	check(project, 400)
	delete(payload, "canvas")
	payload["expectedRevision"] = 2
	check(project, 409)
	payload["expectedRevision"] = 1
	f.put(t, "update credentials set nonce='changed' where id=?", cred)
	check(project, 409)
	f.put(t, "update credentials set nonce='private-nonce' where id=?", cred)
	f.put(t, "update ai_conversations set resources_json='[{}]' where id=?", conversation)
	check(project, 403)
	f.put(t, "update ai_conversations set resources_json='[]' where id=?", conversation)
	block, unblock := "create trigger block_append before insert on audit_logs when new.action='execution_graph.ai_append' begin select raise(abort,'fixture'); end", "drop trigger block_append"
	if driver == "postgres" {
		block, unblock = "alter table audit_logs add constraint block_append check(action<>'execution_graph.ai_append')", "alter table audit_logs drop constraint block_append"
	}
	f.put(t, block)
	check(project, 500)
	f.put(t, unblock)
	count("services", 0)
	count("project_artifact_definitions", 0)
	count("execution_graph_triggers", 0)
	count("execution_graphs where revision=1", 1)
	responses := make(chan *httptest.ResponseRecorder, 3)
	for range 3 {
		go func() { responses <- post(project) }()
	}
	for range 3 {
		r := <-responses
		var v struct{ Data object }
		if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &v) != nil || v.Data["startId"] != d["startId"] || v.Data["revision"] != float64(2) {
			t.Errorf("apply %d %s", r.Code, r.Body.String())
		}
	}
	count("services", 1)
	count("project_artifact_definitions", 1)
	count("project_artifact_definition_services", 1)
	count("execution_graphs where revision=2 and published_version is null", 1)
	count("audit_logs where action='execution_graph.ai_append'", 1)
	count("tasks", 0)
	count("execution_graph_triggers", 5)
	count("execution_graph_triggers where enabled=0 and next_at is null", 5)
	count("execution_graph_triggers where kind='UPSTREAM'", 1)
	count("credentials where type='CUSTOM_SECRET'", 0)
	var configJSON, linkedID string
	if err := f.q.row("select flow_id,config_json from execution_graph_triggers where kind='UPSTREAM'").Scan(&linkedID, &configJSON); err != nil {
		t.Fatal(err)
	}
	cfg, _ := parseObject(configJSON)
	if cfg["upstreamFlowId"] != d["startId"] || cfg["unpublished"] != true || cfg["upstreamStatus"] != "SUCCESS" || linkedID != at(items(at(d, "canvas", "endpoints"))[1], "startId") {
		t.Fatalf("wrong dependency: %v", cfg)
	}
	var saved, service, definition string
	if err := f.q.row("select draft_json from execution_graphs where project_id=?", project).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	if err := f.q.row("select service_id,artifact_definition_id from project_artifact_definition_services").Scan(&service, &definition); err != nil {
		t.Fatal(err)
	}
	graph, _ := parseObject(saved)
	start := findObject(items(at(graph, "canvas", "nodes")), "id", field(d, "startId"))
	linked := findObject(items(at(graph, "canvas", "nodes")), "id", linkedID)
	if len(items(at(graph, "canvas", "endpoints"))) != 5 || at(linked, "start", "release", "serviceId") != service || findObject(items(at(linked, "start", "artifacts")), "artifactDefinitionId", definition)["source"] != "UPSTREAM" || at(start, "position", "y") != float64(800) || at(start, "start", "release", "serviceId") != service || items(at(start, "start", "artifacts"))[0].(object)["artifactDefinitionId"] != definition ||
		strings.Contains(saved, field(obj(d["proposedService"]), "id")) || strings.Contains(saved, field(obj(items(d["proposedArtifacts"])[0]), "id")) {
		t.Error("unexpected applied graph")
	}
	payload["addresses"] = []any{}
	check(project, 409)
	if r := f.do("PATCH", "policies", object{"mode": "CONFIRM", "deniedActions": []string{draftGraphTool}}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	check(project, 403)
}
