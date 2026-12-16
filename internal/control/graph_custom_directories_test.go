package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestCustomTemplateCheckoutRebinding(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := newRuleFixture(t, driver, loc)
		f.base = strings.TrimSuffix(f.base, "triggers")
		repo, target, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'target','target','u',0,0)", target)
		f.put(t, "insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,?,0,0)", target, target, `{"canvas":{"model":"FLOW_V2","nodes":[],"edges":[],"endpoints":[],"templates":[]},"flows":[]}`)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,default_branch,created_at,updated_at) values(?,?,'app','https://git.example.test/app.git','main',0,0),(?,?,'other','https://git.example.test/other.git','main',0,0)", repo, f.project, other, target)
		args := object{"name": "build", "repositoryId": repo, "buildCommand": "echo app", "steps": []object{
			{"kind": "CHECK", "name": "test", "command": "echo app/test", "directory": "app/test"},
			{"kind": "SHELL", "name": "other", "command": "echo app", "directory": "app2/app"},
		}}
		seed := f.post(t, "draft/templates/preview", object{"templateId": "BUILD_ONLY", "expectedRevision": 1, "parameters": args}, 200)
		nodes := items(at(seed, "canvas", "nodes"))
		if len(nodes) != 6 || at(nodes[2], "build", "repoPath") != "app" {
			t.Fatal(seed)
		}
		path := "custom-templates/" + uuid.NewString()
		body := object{"name": "copy", "description": "", "canvas": seed["canvas"]}
		obj(at(nodes[0], "start"))["execution"] = object{"serverIds": []any{}}
		saved := ruleResponse(t, f.call(t, "PUT", f.base+path, body, nil), 200)
		f.put(t, "update repositories set clone_url='https://git.example.test/renamed.git', archived_at=1 where id=?", repo)
		f.base = "projects/" + target + "/execution-graph/" + path
		query := "?sourceProjectId=" + f.project
		bindings := object{}
		request := object{"expectedRevision": 1, "templateRevision": saved["revision"], "requestId": uuid.NewString(), "bindings": bindings}
		first := f.post(t, "/preview"+query, request, 200)
		for _, v := range items(first["parameters"]) {
			param := obj(v)
			bindings[field(param, "id")] = map[string]string{"SERVER": f.server, "REPOSITORY": other, "BRANCH": "main"}[field(param, "kind")]
		}
		if len(bindings) != 3 || first["previewKey"] != nil {
			t.Fatal(first)
		}
		check := func(canvas any) {
			t.Helper()
			ns := items(at(canvas, "nodes"))
			if len(ns) != 6 || at(ns[2], "build", "repoPath") != "other" ||
				at(ns[2], "build", "buildCommand") != "echo app" ||
				at(ns[3], "shell", "directory") != "other/test" ||
				at(ns[3], "shell", "command") != "echo app/test" ||
				at(ns[4], "shell", "directory") != "app2/app" ||
				encode(at(ns[0], "start", "execution", "serverIds")) != encode([]string{f.server}) {
				t.Fatal(canvas)
			}
		}
		preview := f.post(t, "/preview"+query, request, 200)
		check(preview["canvas"])
		request["previewKey"] = preview["previewKey"]
		f.post(t, "/apply"+query, request, 201)
		doc := ruleResponse(t, f.call(t, "GET", strings.TrimSuffix(f.base, "/"+path), nil, nil), 200)
		check(at(doc, "draft", "canvas"))
	})
}

func TestCustomTemplateSharedWorkdir(t *testing.T) {
	start := func(id string) object {
		return object{"type": "START", "id": id, "name": id, "start": object{"sources": []any{object{"id": "src", "repositoryId": id}}}}
	}
	step := object{"directory": "app/test"}
	before := object{"directory": "app/test"}
	canvas := object{"model": "FLOW_V2", "templates": []any{},
		"nodes": []any{start("a"), start("b"),
			object{"type": "SHELL", "name": "before", "id": "before", "shell": before},
			object{"type": "CHECKOUT", "name": "checkout", "id": "checkout"},
			object{"type": "SHELL", "name": "check", "id": "check", "shell": step},
			object{"type": "END", "id": "end", "name": "end"}},
		"edges": []any{object{"from": "a", "to": "before"}, object{"from": "b", "to": "before"},
			object{"from": "before", "to": "checkout"}, object{"from": "checkout", "to": "check"}, object{"from": "check", "to": "end"}},
		"endpoints": []any{object{"startId": "a", "endId": "end"}, object{"startId": "b", "endId": "end"}}}
	b := templateBinder{seen: map[[2]string]object{}, bindings: object{"p1": "first", "p2": "", "p3": "second", "p4": ""}}
	b.remap(canvas, nil, uuid.New())
	for _, p := range b.parameters {
		if p["kind"] == "SERVER" {
			t.Fatal("runtime target became fixed")
		}
	}
	b.targetRoots = map[string]string{"first": "web", "second": "api"}
	roots := object{"a": "app", "b": "app"}
	if err := b.rebaseCheckoutPaths(canvas, roots); err == nil || !strings.Contains(err.Error(), "共享节点") || step["directory"] != "app/test" {
		t.Fatal(err, step)
	}
	b.targetRoots["second"] = "web"
	if err := b.rebaseCheckoutPaths(canvas, roots); err != nil || step["directory"] != "web/test" || before["directory"] != "app/test" {
		t.Fatal(err, step)
	}
}
