package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestCustomTemplateDrafts(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := newRuleFixture(t, driver, loc)
		base := strings.TrimSuffix(f.base, "triggers") + "custom-templates"
		id, artifact, badKind, repo := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.base = base + "/" + id
		service, otherService, otherRepo, otherServer := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'app','app',0,0),(?,?,'alt','alt',0,0)", service, f.project, otherService, f.project)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'other','https://example.test/other.git',0,0)", otherRepo, f.project)
		f.put(t, "insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) select ?,'another','another.invalid',username,credential_id,host_key_fingerprint,0,0 from servers where id=?", otherServer, f.server)
		f.put(t, "update execution_graphs set draft_json=?", `{"canvas":{"model":"FLOW_V2","nodes":[],"edges":[],"endpoints":[],"templates":[]},"flows":[]}`)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'example','https://example.test/app.git',0,0)", repo, f.project)
		f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,relative_path,created_at,updated_at) values(?,?,'web','site','DIRECTORY','','dist',0,0)", artifact, f.project)
		f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,created_at,updated_at) values(?,?,'image','image','DOCKER_IMAGE','',0,0)", badKind, f.project)
		makeNode := func(id, kind string) object { return object{"id": id, "name": id, "type": kind} }
		a, checkout, finish := makeNode("a", "START"), makeNode("checkout", "CHECKOUT"), makeNode("finish", "END")
		a["start"] = object{"sources": []any{object{"id": "src", "repositoryId": repo, "ref": object{"kind": "BRANCH", "value": "main"}}}, "execution": object{"serverId": f.server}}
		finish["finish"] = object{"artifacts": []any{object{"artifactDefinitionId": artifact}}}
		b, deploy, end := makeNode("b", "START"), makeNode("deploy", "SHELL"), makeNode("end", "END")
		b["start"] = object{"allowedSources": []any{"UPSTREAM"}, "release": object{"serviceId": service}, "execution": object{"serverIds": []any{f.server}}, "artifacts": []any{object{"artifactDefinitionId": artifact, "source": "UPSTREAM"}}}
		deploy["shell"] = object{"command": "echo release"}
		edges := []any{object{"from": "a", "to": "checkout"}, object{"from": "checkout", "to": "finish"}, object{"from": "b", "to": "deploy"}, object{"from": "deploy", "to": "end"}}
		endpoints := []any{object{"startId": "a", "endId": "finish"}, object{"startId": "b", "endId": "end"}}
		canvas := object{"model": "FLOW_V2", "nodes": []any{a, checkout, finish, b, deploy, end}, "edges": edges, "endpoints": endpoints, "templates": []any{}}
		input := object{"name": "build and deploy", "description": "copy", "canvas": canvas, "triggers": []any{object{"name": "after", "kind": "UPSTREAM", "flowId": "b", "upstreamFlowId": "a", "upstreamStatus": "SUCCESS", "enabled": true, "secret": "never-save", "receivePath": "/graph-webhooks/hidden"}}}
		call := func(method, path string, body object, status int) object {
			t.Helper()
			return ruleResponse(t, f.call(t, method, path, body, nil), status)
		}
		created := call("PUT", f.base, input, 200)
		if again := call("PUT", f.base, input, 200); created["revision"] != again["revision"] {
			t.Fatal("retry created a new template")
		}
		if stored := call("GET", f.base, nil, 200); strings.Contains(encode(stored), "never-save") || strings.Contains(encode(stored), "graph-webhooks") || at(items(stored["triggers"])[0], "enabled") != false {
			t.Fatal(stored)
		}
		list := f.call(t, "GET", base, nil, nil)
		if list.Code != 200 || !strings.Contains(list.Body.String(), "build and deploy") || strings.Contains(list.Body.String(), "echo release") {
			t.Fatal(list.Body.String())
		}
		f.put(t, "update users set role='VIEWER' where id='u'")
		for _, method := range []string{"GET", "PUT", "DELETE"} {
			call(method, f.base, input, 403)
		}
		f.post(t, "/apply", object{}, 403)
		f.put(t, "update users set role='ADMIN' where id='u'")
		req := object{"templateRevision": created["revision"], "requestId": uuid.NewString(), "expectedRevision": 1, "bindings": object{}}
		params := items(f.post(t, "/preview", req, 200)["parameters"])
		bindings := obj(req["bindings"])
		definition, branch, serviceSlot, repoSlot, targetSlot := "", "", "", "", ""
		for _, v := range params {
			p := obj(v)
			key := field(p, "id")
			bindings[key] = p["default"]
			switch p["kind"] {
			case "DEFINITION":
				if definition != "" {
					t.Fatal("shared producer/consumer must use one binding")
				}
				definition = key
			case "BRANCH":
				branch = key
			case "SERVICE":
				serviceSlot = key
			case "REPOSITORY":
				repoSlot = key
			case "SERVER":
				targetSlot = key
			}
		}
		if len(params) != 6 || branch == "" || definition == "" {
			t.Fatal(params)
		}
		bindings[definition] = badKind
		if got := f.post(t, "/preview", req, 200); got["previewKey"] != nil || len(items(got["problems"])) != 1 {
			t.Fatal(got)
		}
		f.post(t, "/apply", req, 400)
		f.count(t, "execution_graphs where revision=1", 1)
		bindings[definition] = artifact
		f.put(t, "update users set role='OPERATOR' where id='u'")
		f.post(t, "/apply", req, 403)
		f.put(t, "update users set role='ADMIN' where id='u'")
		var starts []string
		for i, name := range []string{"first", "second"} {
			bindings[branch] = name
			if i == 1 {
				bindings[repoSlot], bindings[serviceSlot], bindings[targetSlot] = otherRepo, otherService, otherServer
			}
			req["expectedRevision"] = i + 1
			req["requestId"] = uuid.NewString()
			preview := f.post(t, "/preview", req, 200)
			req["previewKey"] = preview["previewKey"]
			if req["previewKey"] == nil {
				t.Fatal(preview)
			}
			nodes := items(at(preview, "canvas", "nodes"))
			rule := obj(items(preview["triggers"])[0])
			if at(items(at(nodes[0], "start", "sources"))[0], "repositoryId") != bindings[repoSlot] || at(nodes[3], "start", "release", "serviceId") != bindings[serviceSlot] || items(at(nodes[3], "start", "execution", "serverIds"))[0] != bindings[targetSlot] || at(nodes[0], "start", "execution", "serverId") != f.server {
				t.Fatal("bindings lost or leaked across copies", preview)
			}
			if encode(at(nodes[3], "start", "allowedSources")) != `["UPSTREAM"]` {
				t.Fatal("template dropped explicit entry sources")
			}
			if rule["upstreamFlowId"] != at(nodes[0], "id") || rule["flowId"] != at(nodes[3], "id") || at(items(at(nodes[0], "start", "sources"))[0], "ref", "value") != name {
				t.Fatal(preview)
			}
			f.count(t, "execution_graph_triggers", i)
			applied := f.post(t, "/apply", req, 201)
			starts = append(starts, field(applied, "startId"))
			if again := f.post(t, "/apply", req, 201); again["startId"] != applied["startId"] {
				t.Fatal(again)
			}
			f.count(t, "execution_graph_triggers where enabled=0", i+1)
		}
		if starts[0] == starts[1] {
			t.Fatal("reused identifiers")
		}
		canvas["nodes"] = []any{b, deploy, end}
		canvas["endpoints"] = endpoints[1:]
		canvas["edges"] = edges[2:]
		input["expectedRevision"] = created["revision"]
		obj(deploy["shell"])["command"] = "echo updated"
		changed := call("PUT", f.base, input, 200)
		input["name"] = "stale"
		call("PUT", f.base, input, 409)
		req["expectedRevision"] = 3
		f.post(t, "/preview", req, 409)
		req["templateRevision"], req["requestId"], req["bindings"] = changed["revision"], uuid.NewString(), object{}
		for _, v := range items(f.post(t, "/preview", req, 200)["parameters"]) {
			p := obj(v)
			value := field(p, "default")
			if p["kind"] == "UPSTREAM" {
				if value != "" {
					t.Fatal("external producer was silently kept")
				}
				value = starts[1]
			}
			obj(req["bindings"])[field(p, "id")] = value
		}
		last := f.post(t, "/preview", req, 200)
		if at(items(last["triggers"])[0], "upstreamFlowId") != starts[1] {
			t.Fatal(last)
		}
		req["previewKey"] = last["previewKey"]
		f.post(t, "/apply", req, 201)
		call("DELETE", f.base+"?expectedRevision="+field(created, "revision"), nil, 409)
		call("DELETE", f.base+"?expectedRevision="+field(changed, "revision"), nil, 200)
		call("GET", f.base, nil, 404)
		f.count(t, "execution_graph_triggers where enabled=0", 3)
		f.count(t, "execution_graph_versions", 1)
		f.count(t, "execution_flow_runs", 0)
		doc := call("GET", strings.TrimSuffix(base, "/custom-templates"), nil, 200)
		if len(items(at(doc, "draft", "flows"))) != 5 || strings.Count(encode(at(doc, "draft", "canvas")), "echo release") != 2 || strings.Count(encode(at(doc, "draft", "canvas")), "echo updated") != 1 {
			t.Fatal(doc)
		}
	})
}

func TestCustomTemplateNoSecrets(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := newRuleFixture(t, driver, loc)
		path := strings.TrimSuffix(f.base, "triggers") + "custom-templates/" + uuid.NewString()
		raw := obj(items(f.def["flows"])[0])
		entry := obj(items(raw["nodes"])[0])
		credential := uuid.NewString()
		obj(entry["start"])["environmentEntries"] = []any{object{"kind": "VARIABLE", "key": "MY_VALUE", "value": "private-value"}, object{"kind": "VARIABLE", "key": "MY_KEY", "credentialId": credential}}
		c := object{"model": "FLOW_V2", "nodes": raw["nodes"], "edges": raw["edges"], "endpoints": []any{object{"startId": "start", "endId": "end"}}, "templates": []any{}}
		body := object{"canvas": c, "name": "vars", "description": "https://example.test/api/v1/graph-webhooks/old", "triggers": []any{}}
		ruleResponse(t, f.call(t, "PUT", path, body, nil), 400)
		body["description"] = ""
		ruleResponse(t, f.call(t, "PUT", path, body, nil), 200)
		stored := ruleResponse(t, f.call(t, "GET", path, nil, nil), 200)
		if strings.Contains(encode(stored), "private-value") || strings.Contains(encode(stored), credential) {
			t.Fatal(stored)
		}
		f.count(t, "audit_logs where details_json like '%private-value%'", 0)
	})
}

func TestCustomTemplateCrossProject(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := newRuleFixture(t, driver, loc)
		target, id := uuid.NewString(), uuid.NewString()
		src := strings.TrimSuffix(f.base, "triggers") + "custom-templates/" + id
		f.base = strings.Replace(src, f.project, target, 1)
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'destination','destination','u',0,0)", target)
		f.put(t, "insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,?,0,0)", target, target, `{"canvas":{"model":"FLOW_V2","nodes":[],"edges":[],"endpoints":[],"templates":[]},"flows":[]}`)
		raw := obj(items(f.def["flows"])[0])
		original, newSet := uuid.NewString(), uuid.NewString()
		for project, set := range map[string]string{f.project: original, target: newSet} {
			f.put(t, "insert into project_environment_sets(id,project_id,name,created_at,updated_at) values(?,?,'vars',0,0)", set, project)
		}
		obj(at(items(raw["nodes"])[0], "start"))["environmentEntries"] = []any{object{"kind": "SET", "environmentSetId": original}}
		c := object{"model": "FLOW_V2", "nodes": raw["nodes"], "edges": raw["edges"], "endpoints": []any{object{"startId": "start", "endId": "end"}}, "templates": []any{}}
		body := object{"canvas": c, "name": "vars", "description": "", "triggers": []any{}}
		tplt := ruleResponse(t, f.call(t, "PUT", src, body, nil), 200)
		ruleResponse(t, f.call(t, "GET", f.base, nil, nil), 404)
		query := "?sourceProjectId=" + f.project
		values := object{}
		req := object{"templateRevision": tplt["revision"], "requestId": uuid.NewString(), "expectedRevision": 1, "bindings": values}
		p := f.post(t, "/preview"+query, req, 200)
		if strings.Contains(encode(p), original) || p["canvas"] != nil {
			t.Fatal("source binding exposed", p)
		}
		for _, v := range items(p["parameters"]) {
			param := obj(v)
			if param["default"] != nil {
				t.Fatal("inherited source id", param)
			}
			values[field(param, "id")] = map[string]string{"SET": original, "SERVER": f.server}[field(param, "kind")]
		}
		f.post(t, "/apply"+query, req, 400)
		for key, id := range values {
			if id == original {
				values[key] = newSet
			}
		}
		p = f.post(t, "/preview"+query, req, 200)
		req["previewKey"] = p["previewKey"]
		if req["previewKey"] == nil || strings.Contains(encode(p), original) {
			t.Fatal(p)
		}
		f.put(t, "update servers set is_active=0 where id=?", f.server)
		f.post(t, "/apply"+query, req, 400)
		f.count(t, "execution_graphs where revision=1", 2)
		f.put(t, "update servers set is_active=1 where id=?", f.server)
		f.post(t, "/apply"+query, req, 201)
		f.count(t, "execution_graphs where project_id=? and revision=2 and draft_json like ? and draft_json not like ?", 1, target, "%"+newSet+"%", "%"+original+"%")
	})
}

// The built-in expansion is the exact DTO passed by "复制为自定义模板".
func TestCustomBuiltinDistribution(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := newRuleFixture(t, driver, loc)
		source := strings.TrimSuffix(f.base, "triggers")
		f.base = source
		destination, template, original, remapped := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'target','target','u',0,0)", destination)
		f.put(t, "insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,?,0,0)", destination, destination, `{"canvas":{"model":"FLOW_V2","nodes":[],"edges":[],"endpoints":[],"templates":[]},"flows":[]}`)
		f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,relative_path,created_at,updated_at) values(?,?,'web','site','DIRECTORY','','dist',0,0),(?,?,'ui','frontend','DIRECTORY','','build',0,0)", original, f.project, remapped, destination)
		args := object{"name": "构建", "serverIds": []string{f.server}, "buildCommand": "make", "artifactIds": []string{original}, "downstream": []object{{"name": "部署", "deployCommand": `test -d "$VEYOPS_ARTIFACT_SITE"`, "serverIds": []string{f.server}, "artifactSlugs": []string{"site"}}}}
		seed := f.post(t, "draft/templates/preview", object{"templateId": "BUILD_DISTRIBUTE", "parameters": args, "expectedRevision": 1}, 200)
		path := "custom-templates/" + template
		body := object{"name": "site", "description": "release", "canvas": seed["canvas"], "triggers": seed["triggers"]}
		created := ruleResponse(t, f.call(t, "PUT", source+path, body, nil), 200)
		next := selectFields(created, "canvas", "triggers", "name", "description")
		next["expectedRevision"] = created["revision"]
		before := encode(items(at(next, "canvas", "nodes"))[1])
		obj(at(items(at(next, "canvas", "nodes"))[4], "shell"))["command"] = `ls "$VEYOPS_ARTIFACT_SITE"`
		updated := ruleResponse(t, f.call(t, "PUT", source+path, next, nil), 200)
		if encode(items(at(updated, "canvas", "nodes"))[1]) != before || encode(updated["triggers"]) != encode(created["triggers"]) {
			t.Fatal("editing a deployment changed the producer or its dependency")
		}
		f.base = "projects/" + destination + "/execution-graph/" + path
		query := "?sourceProjectId=" + f.project
		bindings := object{}
		req := object{"requestId": uuid.NewString(), "expectedRevision": 1, "templateRevision": updated["revision"], "bindings": bindings}
		p := f.post(t, "/preview"+query, req, 200)
		if strings.Contains(encode(p), "ssh-token") || strings.Contains(encode(p), original) {
			t.Fatal("exposed internal options")
		}
		for _, v := range items(p["parameters"]) {
			param := obj(v)
			bindings[field(param, "id")] = map[string]string{"DEFINITION": remapped, "SERVER": f.server}[field(param, "kind")]
		}
		preview := f.post(t, "/preview"+query, req, 200)
		if preview["previewKey"] == nil {
			t.Fatal(preview)
		}
		nodes := items(at(preview, "canvas", "nodes"))
		input := obj(items(at(nodes[3], "start", "artifacts"))[0])
		if input["key"] != "SITE" || input["source"] != "UPSTREAM" || input["artifactDefinitionId"] != remapped || at(items(at(nodes[2], "finish", "artifacts"))[0], "artifactDefinitionId") != remapped || at(nodes[4], "shell", "command") != `ls "$VEYOPS_ARTIFACT_SITE"` {
			t.Fatal("incorrect cross-project copy", preview)
		}
		req["previewKey"] = preview["previewKey"]
		f.put(t, "update servers set host_key_fingerprint='different' where id=?", f.server)
		f.post(t, "/apply"+query, req, 409)
		f.count(t, "execution_graph_triggers", 0)
		req["previewKey"] = f.post(t, "/preview"+query, req, 200)["previewKey"]
		f.post(t, "/apply"+query, req, 201)
		f.count(t, "execution_graph_triggers where enabled=0 and project_id=?", 1, destination)
		f.count(t, "execution_graphs where revision=1 and project_id=?", 1, f.project)
		f.count(t, "execution_flow_runs", 0)
	})
}
