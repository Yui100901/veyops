package control

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestProjectDeploymentDraft(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		router := chi.NewRouter()
		f.q.api.Register(router, map[string]bool{"execution-graphs": true, "deployment-config": true}, "template")
		f.router = router
		f.base = "projects"
		f.post(t, "", object{"name": "invalid", "slug": "invalid", "initialCanvas": "BUILD_DEPLOY"}, 400)
		f.count(t, "projects where slug='invalid'", 0)
		project := field(f.post(t, "", object{"name": "new project", "slug": "new-project", "initialCanvas": "EMPTY"}, 201), "id")
		f.base = "projects/" + project + "/execution-graph/"
		args := object{"serverIds": []string{f.server}, "name": "deliver", "steps": []object{{"name": "build", "kind": "BUILD", "directory": "web", "command": "make"}}, "deployCommand": "make deploy", "postDeployChecks": []object{{"name": "business", "command": "make verify"}}}
		b := object{"templateId": "BUILD_DEPLOY", "parameters": args, "expectedRevision": 1}
		p := f.post(t, "draft/templates/preview", b, 200)
		f.count(t, "execution_graphs where project_id=? and revision=1 and published_version is null", 1, project)
		nodes := items(at(p, "canvas", "nodes"))
		if len(nodes) != 5 || at(nodes[1], "build", "repoPath") != "web" || at(nodes[3], "operation") != "CHECK" || at(nodes[3], "shell", "command") != "make verify" {
			t.Fatal("lost directory or post-deploy check", nodes)
		}
		if d := at(nodes[0], "start", "deployment"); at(d, "writeNodeId") != at(nodes[2], "id") || at(d, "verificationNodeId") != at(nodes[3], "id") || at(d, "scope") != "project-default" {
			t.Fatal("unbound verification", d)
		}
		b["previewKey"] = p["previewKey"]
		f.post(t, "draft/templates/append", b, 201)
		f.post(t, "draft/templates/append", b, 409)
		f.count(t, "execution_graphs where project_id=? and revision=2 and published_version is null", 1, project)
		f.count(t, "execution_graph_triggers where project_id=?", 0, project)
		f.count(t, "execution_flow_runs where project_id=?", 0, project)
		var raw string
		if err := f.q.row("select draft_json from execution_graphs where project_id=?", project).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		draft, _ := parseObject(raw)
		obj(items(at(draft, "canvas", "nodes"))[1])["name"] = "changed"
		if result := f.post(t, "validate", object{"definition": draft}, 201); len(items(result["issues"])) > 0 {
			t.Fatal(result)
		}
	})
}

func TestBuiltinDistribution(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := newRuleFixture(t, driver, loc)
		f.base = strings.TrimSuffix(f.base, "triggers") + "draft/templates"
		empty := object{"canvas": object{"model": "FLOW_V2", "nodes": []any{}, "edges": []any{}, "endpoints": []any{}, "templates": []any{}}, "flows": []any{}}
		f.put(t, "update execution_graphs set draft_json=? where project_id=?", encode(empty), f.project)
		file, image, site, other, third := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,relative_path,created_at,updated_at) values(?,?,'web','site','DIRECTORY','','dist',0,0),(?,?,'config','config','FILE','','compose.yml',0,0),(?,?,'api','api','DOCKER_IMAGE','',null,0,0)", site, f.project, file, f.project, image, f.project)
		for _, s := range []string{other, third} {
			f.put(t, "insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) select ?,?,?,'ops',credential_id,'fp',0,0 from servers where id=?", s, s, s+".invalid", f.server)
		}
		first := object{"name": "站点部署", "deployCommand": "test -d \"$VEYOPS_ARTIFACT_SITE\"", "serverIds": []string{other, third}, "artifactSlugs": []string{"site"}}
		args := object{"name": "构建", "serverIds": []string{f.server}, "buildCommand": "make", "artifactIds": []string{site}, "downstream": []object{first}}
		body := object{"templateId": "BUILD_DISTRIBUTE", "parameters": args, "expectedRevision": 1}
		preview := f.post(t, "/preview", body, 200)
		targets := items(preview["targetReview"])
		if len(targets) != 3 || at(findObject(targets, "serverId", other), "automaticGrantRequired") != true {
			t.Fatal("missing target grant warning", targets)
		}
		// Adding a production boundary after preview invalidates the receipt,
		// but never prevents preparing a draft for an independent review.
		envID := uuid.NewString()
		env := releaseEnvironment{ID: envID, ProjectID: f.project, Name: "production", ServerIDs: []string{other}, FlowIDs: []string{"start"}, Revision: "1"}
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0),(?,?,0)", resourceEnvironmentPrefix+envID, encode(env), releaseProtectionPrefix+envID, encode(releaseProtection{EnvironmentID: envID, Revision: "2", ApproverIDs: []string{"synthetic-reviewer"}}))
		body["previewKey"] = preview["previewKey"]
		f.post(t, "/append", body, 409)
		delete(body, "previewKey")
		reviewed := f.post(t, "/preview", body, 200)
		if at(findObject(items(reviewed["targetReview"]), "serverId", other), "protected") != true || strings.Contains(encode(reviewed), "synthetic-reviewer") {
			t.Fatal("protection receipt invalid")
		}
		f.put(t, "delete from system_settings where key=? or key=?", resourceEnvironmentPrefix+envID, releaseProtectionPrefix+envID)
		f.count(t, "execution_graph_triggers", 0)
		f.count(t, "execution_graphs where revision=1", 1)
		nodes := items(at(preview, "canvas", "nodes"))
		if len(nodes) != 6 || encode(at(nodes[3], "start", "allowedSources")) != `["UPSTREAM"]` || len(items(at(nodes[3], "start", "execution", "serverIds"))) != 2 || at(nodes[1], "operation") != "BUILD" || at(nodes[4], "operation") != "SHELL" || at(items(at(nodes[3], "start", "artifacts"))[0], "source") != "UPSTREAM" {
			t.Fatal("one producer, two targets expected", preview)
		}
		rule := obj(items(preview["triggers"])[0])
		if rule["enabled"] != false || rule["kind"] != "UPSTREAM" || rule["upstreamStatus"] != "SUCCESS" || rule["upstreamFlowId"] != at(nodes[0], "id") || rule["flowId"] != at(nodes[3], "id") {
			t.Fatal("missing exact success edge", rule)
		}
		body["previewKey"] = preview["previewKey"]
		args["buildCommand"] = "make all"
		f.post(t, "/append", body, 409)
		args["buildCommand"] = "make"
		f.put(t, "update servers set host_key_fingerprint='changed' where id=?", other)
		f.post(t, "/append", body, 409)
		f.count(t, "execution_graphs where revision=1", 1)
		body["previewKey"] = f.post(t, "/preview", body, 200)["previewKey"]
		saved := f.post(t, "/append", body, 201)
		f.post(t, "/append", body, 409)
		f.count(t, "execution_graphs where revision=2 and published_version=1", 1)
		f.count(t, "execution_graph_triggers where enabled=0 and next_at is null", 1)
		f.count(t, "execution_graph_triggers", 1)
		f.count(t, "execution_flow_runs", 0)
		f.count(t, "execution_graph_versions", 1)
		// Adding an existing-upstream deployment never duplicates its producer.
		link := object{"name": "上游成功", "kind": "UPSTREAM", "upstreamFlowId": saved["startId"]}
		input := object{"source": "UPSTREAM", "artifactDefinitionId": site}
		child := object{"name": "站点部署", "deployCommand": "test -d dist", "artifactInputs": []object{input}, "triggers": []object{link}, "serverIds": []string{f.server}}
		existing := object{"templateId": "FROM_UPSTREAM", "expectedRevision": 2, "parameters": child}
		link["upstreamStatus"] = "FAILED"
		f.post(t, "/preview", existing, 400)
		delete(link, "upstreamStatus")
		input["artifactDefinitionId"] = file
		f.post(t, "/preview", existing, 400)
		input["artifactDefinitionId"] = site
		reuse := f.post(t, "/preview", existing, 200)
		if len(items(at(reuse, "canvas", "endpoints"))) != 1 || at(items(reuse["triggers"])[0], "upstreamFlowId") != saved["startId"] {
			t.Fatal("existing producer not reused", reuse)
		}
		existing["previewKey"] = reuse["previewKey"]
		f.post(t, "/append", existing, 201)
		// Fan out the same build into two independent deployment entries.
		body["templateId"], body["expectedRevision"] = "SPLIT_DEPLOY", 3
		args["artifactIds"] = []string{site, image, file}
		args["dockerfilePath"] = "Dockerfile"
		args["downstream"] = []object{first, {"name": "容器部署", "deployCommand": "test -n \"$VEYOPS_ARTIFACT_API\"", "serverIds": []string{third}, "artifactSlugs": []string{"api", "config"}}}
		f.put(t, "update users set role='OPERATOR' where id='u'")
		f.post(t, "/preview", body, 403)
		f.put(t, "update users set role='ADMIN' where id='u'")
		split := f.post(t, "/preview", body, 200)
		if len(items(at(split, "canvas", "endpoints"))) != 3 || len(items(split["triggers"])) != 2 {
			t.Fatal("missing split", split)
		}
		body["previewKey"] = split["previewKey"]
		f.post(t, "/append", body, 201)
		f.count(t, "execution_graph_triggers where enabled=0", 4)
		f.count(t, "execution_graphs where revision=4 and published_version=1", 1)
		var json string
		if err := f.q.row("select draft_json from execution_graphs where project_id=?", f.project).Scan(&json); err != nil {
			t.Fatal(err)
		}
		def, err := parseObject(json)
		if err != nil {
			t.Fatal(err)
		}
		if len(items(def["flows"])) != 6 || findObject(items(def["flows"]), "id", field(saved, "startId")) == nil || !strings.Contains(json, "站点部署（2）") {
			t.Fatal("append overwrote an existing entry or failed to disambiguate names")
		}
	})
}

// Reuse the isolated loopback SSH homes from TestGraphPathRun, this time
// without hand-assembling any flow, publication or trigger in SQL.
func testBuiltinTemplateRun(t *testing.T, fixture ruleFixture, second, firstHome, secondHome string, waitRun func(string, string)) {
	t.Helper()
	f := fixture
	f.project = uuid.NewString()
	f.base = "projects/" + f.project + "/execution-graph"
	dir, file, image := uuid.NewString(), uuid.NewString(), uuid.NewString()
	f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'builtin','builtin','user',0,0)", f.project)
	empty := object{"canvas": object{"model": "FLOW_V2", "nodes": []any{}, "edges": []any{}, "endpoints": []any{}, "templates": []any{}}, "flows": []any{}}
	f.put(t, "insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,?,0,0)", f.project, f.project, encode(empty))
	f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,relative_path,created_at,updated_at) values(?,?,'site','site','DIRECTORY','','site',0,0),(?,?,'revision','revision','FILE','','revision.txt',0,0)", dir, f.project, file, f.project)
	f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,created_at,updated_at) values(?,?,'app','app','DOCKER_IMAGE','',0,0)", image, f.project)
	args := object{
		"dockerfilePath": "Dockerfile",
		"name":           "build once", "artifactIds": []string{dir, file, image}, "serverIds": []string{f.server},
		"buildCommand": `test ! -f "$HOME/builtin-build" && mkdir site out && printf "FROM scratch\nCOPY out/readme /app\n" > Dockerfile && printf payload > out/readme && printf '%s' "$VEYOPS_FLOW_RUN_ID" > site/value && cp site/value revision.txt && cp site/value "$HOME/builtin-build"`,
		"downstream": []object{{"name": "consume", "serverIds": []string{f.server, second}, "artifactSlugs": []string{"site", "revision", "app"},
			"deployCommand": `test "$VEYOPS_ARTIFACT_APP" = "app:run-$(cat "$VEYOPS_ARTIFACT_REVISION")" && cmp "$VEYOPS_ARTIFACT_SITE/value" "$VEYOPS_ARTIFACT_REVISION" && cat "$VEYOPS_ARTIFACT_REVISION" >> "$HOME/builtin-consumed"`}},
	}
	body := object{"expectedRevision": 1, "templateId": "BUILD_DISTRIBUTE", "parameters": args}
	body["previewKey"] = f.post(t, "/draft/templates/preview", body, 200)["previewKey"]
	saved := f.post(t, "/draft/templates/append", body, 201)
	f.post(t, "/publish", object{"expectedRevision": saved["revision"]}, 201)
	rule := obj(items(saved["triggers"])[0])
	f.count(t, "execution_graph_triggers where project_id=? and enabled=0", 1, f.project)
	config := object{"kind": "UPSTREAM", "name": rule["name"], "flowId": rule["flowId"], "upstreamFlowId": saved["startId"], "upstreamStatus": "SUCCESS", "enabled": true, "version": 1}
	ruleResponse(t, f.call(t, "PATCH", f.base+"/triggers/"+field(rule, "id"), config, nil), 200)
	run := func(want string) string {
		t.Helper()
		path := "/flows/" + field(saved, "startId") + "/"
		probe := f.post(t, path+"preview", object{"version": 1}, 201)
		result := f.post(t, path+"run", object{"version": 1, "idempotencyKey": uuid.NewString(), "expectedConfigurationHash": probe["configurationHash"]}, 201)
		id := field(result, "id")
		waitRun(id, want)
		for range 2 {
			if err := f.q.api.GraphTriggerSweep()(t.Context(), now()+1000); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	runID := run("SUCCESS")
	children, err := f.q.rows("select id from execution_flow_runs where project_id=? and trigger_type='UPSTREAM'", f.project)
	if err != nil || len(children) != 2 {
		events, _ := f.q.rows("select status,error from execution_graph_trigger_events")
		t.Fatalf("expected one child per target, got %d: %v %v", len(children), err, events)
	}
	for _, child := range children {
		waitRun(field(child, "id"), "SUCCESS")
	}
	run("FAILED")
	f.count(t, "execution_flow_runs where project_id=? and trigger_type='UPSTREAM'", 2, f.project)
	for _, home := range []string{firstHome, secondHome} {
		got, err := os.ReadFile(filepath.Join(home, "builtin-consumed"))
		if err != nil || string(got) != runID {
			t.Fatalf("expected exactly one copy of %s, got %q: %v", runID, got, err)
		}
	}
}
