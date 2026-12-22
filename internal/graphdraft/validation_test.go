package graphdraft

import (
	"reflect"
	"strings"
	"testing"
)

func publicationCanvas(start, action, finish Object) Object {
	action["id"] = "run"
	action["name"] = "执行"
	return Object{"model": "FLOW_V2", "nodes": []any{
		Object{"id": "begin", "name": "开始", "type": "START", "start": start},
		action, Object{"id": "finish", "name": "结束", "type": "END", "finish": finish},
	}, "templates": []any{}, "edges": []any{Object{"from": "begin", "to": "run"}, Object{"from": "run", "to": "finish"}}, "endpoints": []any{Object{"startId": "begin", "endId": "finish"}}}
}

func TestPublicationValidation(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	source := Object{"id": "code", "repositoryId": id}
	log := func() Object { return Object{"type": "LOG", "message": "ok"} }
	shell := func() Object {
		return Object{"type": "FUNCTION", "operation": "SHELL", "shell": Object{"command": "echo hello"}}
	}
	cases := []struct {
		name                  string
		start, action, finish Object
		field, message        string
	}{
		{"valid", Object{}, log(), Object{}, "", ""},
		{"remote build", Object{}, Object{"type": "BUILD", "build": Object{"dockerfilePath": "Dockerfile"}}, Object{}, "", ""},
		{"valid checkout", Object{"sources": []any{source}, "environmentEntries": []any{Object{"kind": "FILE", "sourceId": "code", "path": "prod/.env"}}}, Object{"type": "CHECKOUT"}, Object{}, "", ""},
		{"pin explicit module", Object{"sources": []any{Object{"id": "code", "repositoryId": id, "submodules": []any{Object{"path": "libs/a", "repositoryId": "11111111-2222-4333-8444-555555555554"}}}}}, Object{"type": "CHECKOUT"}, Object{}, "", ""},
		{"reject nested link", Object{"sources": []any{Object{"id": "code", "repositoryId": id, "submodules": []any{Object{"path": "lib", "repositoryId": "11111111-2222-4333-8444-555555555554"}, Object{"path": "Lib/a", "repositoryId": "11111111-2222-4333-8444-555555555553"}}}}}, Object{"type": "CHECKOUT"}, Object{}, "start.sources.code.submodules", "独立子仓"},
		{"missing checkout", Object{"sources": []any{source}}, log(), Object{}, "start.sources", "请添加代码拉取动作"},
		{"missing repository", Object{}, Object{"type": "CHECKOUT"}, Object{}, "start.sources", "请配置代码拉取使用的项目仓库"},
		{"invalid reference", Object{"sources": []any{Object{"id": "code", "repositoryId": id, "ref": Object{"kind": "BRANCH", "value": "feat/../a"}}}}, Object{"type": "CHECKOUT"}, Object{}, "start.sources.code.ref", "请选择有效的分支"},
		{"directory", Object{}, Object{"type": "SHELL", "shell": Object{"directory": "foo/../out", "command": "ls"}}, Object{}, "shell.directory", "相对路径"},
		{"missing command", Object{}, Object{"type": "BUILD"}, Object{}, "build.buildCommand", "请填写构建命令"},
		{"missing delay", Object{}, Object{"type": "DELAY"}, Object{}, "", "延时节点"},
		{"log", Object{}, Object{"type": "LOG"}, Object{}, "", "请填写日志节点消息"},
		{"duplicate environment key", Object{"variables": []any{Object{"key": "X", "value": "abc"}, Object{"key": "X", "value": "def"}}}, log(), Object{}, "start.variables.X", "变量名不能重复"},
		{"safe override", Object{"environmentEntries": []any{Object{"kind": "VARIABLE", "key": "X", "value": "abc"}, Object{"kind": "VARIABLE", "key": "X", "value": "def"}}}, log(), Object{}, "", ""},
		{"reserved key", Object{"variables": []any{Object{"key": "veyops_bad", "value": "1"}}}, log(), Object{}, "start.variables.veyops_bad", "已保留"},
		{"variable credential", Object{"variables": []any{Object{"key": "A", "value": "password=hidden"}}}, log(), Object{}, "start.variables.A", "明文凭据"},
		{"file outside repo", Object{"sources": []any{source}, "environmentEntries": []any{Object{"kind": "FILE", "sourceId": "code", "path": "foo/.git/config"}}}, Object{"type": "CHECKOUT"}, Object{}, "start.environmentEntries.0.path", "相对文件路径"},
		{"server selection conflict", Object{"execution": Object{"serverId": id, "serverIds": []any{id}}}, log(), Object{}, "start.execution.serverId", "一组固定"},
		{"empty server selection", Object{"execution": Object{"serverIds": []any{}}}, log(), Object{}, "start.execution.serverId", "至少选择一台"},
		{"fixed artifact without version", Object{"artifacts": []any{Object{"source": "FIXED", "artifactDefinitionId": id}}}, log(), Object{}, "start.artifacts.0.artifactId", "固定"},
		{"artifact needs workspace", Object{}, log(), Object{"artifacts": []any{Object{"artifactDefinitionId": id}}}, "finish.artifacts.0.artifactDefinitionId", "工作区"},
		{"artifact build", Object{}, shell(), Object{"artifacts": []any{Object{"artifactDefinitionId": id, "buildNodeId": "run"}}}, "finish.artifacts.0.buildNodeId", "Dockerfile"},
		{"artifact image repository", Object{}, shell(), Object{"artifacts": []any{Object{"artifactDefinitionId": id, "pushRegistryId": id, "pushRepository": "image:latest"}}}, "finish.artifacts.0.pushRepository", "仓库路径"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original := publicationCanvas(tc.start, tc.action, tc.finish)
			canvas, err := DraftFields(Object{"canvas": original})
			if err != nil {
				t.Fatal("should be editable:", err)
			}
			if _, err = Compile(canvas, false); err != nil {
				t.Fatal("draft derivation failed:", err)
			}
			def, err := CompilePublication(canvas)
			if tc.message == "" {
				if err != nil || len(list(def, "flows")) != 1 {
					t.Fatal(def, err)
				}
				return
			}
			issues := PublicationIssues(err)
			if len(issues) != 1 || str(issues[0], "flowId") != "begin" || str(issues[0], "fieldId") != tc.field || !strings.Contains(str(issues[0], "message"), tc.message) || strings.Contains(str(issues[0], "message"), "hidden") {
				t.Fatal(issues)
			}
		})
	}
}

func TestPublicationKeepsProjectionOrder(t *testing.T) {
	canvas := publicationCanvas(Object{}, Object{"type": "LOG", "message": "side"}, Object{})
	// End is reachable directly and after another branch. The persisted snapshot
	// keeps BFS order, but END must still be checked as the final node.
	canvas["edges"] = append([]any{Object{"from": "begin", "to": "finish"}}, list(canvas, "edges")...)
	normalized, err := DraftFields(Object{"canvas": canvas})
	if err != nil {
		t.Fatal(err)
	}
	def, err := CompilePublication(normalized)
	if err != nil {
		t.Fatal(err)
	}
	flow := list(def, "flows")[0].(Object)
	var order []string
	for _, node := range list(flow, "nodes") {
		order = append(order, str(node.(Object), "id"))
	}
	if !reflect.DeepEqual(order, []string{"begin", "finish", "run"}) {
		t.Fatal(order)
	}
	if last := publicationOrder(flow)[2]["id"]; last != "finish" {
		t.Fatal(last)
	}
}

func TestPublicationDiagnosticsByFlow(t *testing.T) {
	template, err := Template("MINIMAL_CI_CD", "DIRECTORY", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = CompilePublication(publicationMap(template["canvas"]))
	issues := PublicationIssues(err)
	if len(issues) != 3 {
		t.Fatal(issues)
	}
	for i, field := range []string{"start.sources.source.repositoryId", "start.sources.source.repositoryId", "shell.command"} {
		if issues[i]["fieldId"] != field || issues[i]["fieldSection"] != "execution" || issues[i]["severity"] != "ERROR" {
			t.Fatal(issues)
		}
	}
}

func TestPublicationTopologyDiagnostics(t *testing.T) {
	graph := func() Object { return publicationCanvas(Object{}, Object{"type": "LOG", "message": "ok"}, Object{}) }
	test := func(c Object, message string, edge Object) {
		t.Helper()
		normalized, err := DraftFields(Object{"canvas": c})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = Compile(normalized, false); err != nil {
			t.Fatal("unfinished graph was not editable", err)
		}
		_, err = CompilePublication(normalized)
		issues := PublicationIssues(err)
		if len(issues) != 1 || issues[0]["message"] != message || !reflect.DeepEqual(publicationMap(issues[0]["edge"]), edge) {
			t.Fatal(issues)
		}
	}
	c := graph()
	c["edges"] = list(c, "edges")[:1]
	test(c, "「开始」 → 「开始」 · 通往「执行」的出线无法到达已配对的结束节点。路径必须全部到达对应结束，请检查连线或配置执行流范围", Object{"from": "begin", "to": "run"})
	c["edges"] = []any{}
	test(c, "「开始」 → 「开始」 · 路径必须全部到达已配对的结束节点，请检查连线", nil)
	c = graph()
	list(c, "edges")[0].(Object)["when"] = "TRUE"
	test(c, "节点「开始」的连线不完整。检查入口与出口，每个条件或发布结果出口须连接一条线", nil)
	c = graph()
	c["endpoints"] = []any{}
	test(c, "每张图须包含 1 到 50 个执行流", nil)
	for _, key := range []string{"nodes", "templates", "edges", "endpoints"} {
		for _, value := range []any{nil, []any(nil), []any{nil}, []any{Object(nil)}} {
			c = graph()
			c[key] = value
			if _, err := CompilePublication(c); err == nil {
				t.Fatalf("accepted invalid %s: %#v", key, value)
			}
		}
	}
}

func TestPublicationRejectsDuplicateConditionExit(t *testing.T) {
	c := publicationCanvas(Object{}, Object{"type": "CONDITION", "condition": Object{"key": "input", "value": "yes"}}, Object{})
	c["nodes"] = append(list(c, "nodes"), Object{"id": "note", "name": "Log", "type": "LOG", "message": "ok"})
	invalid := Object{"from": "run", "to": "note", "when": "TRUE"}
	c["edges"] = []any{Object{"from": "begin", "to": "run"}, Object{"from": "run", "to": "finish", "when": "TRUE"}, invalid, Object{"from": "note", "to": "finish"}}
	normalized, err := DraftFields(Object{"canvas": c})
	if err != nil {
		t.Fatal(err)
	}
	_, err = CompilePublication(normalized)
	issues := PublicationIssues(err)
	if len(issues) != 1 || issues[0]["nodeId"] != "run" || !reflect.DeepEqual(issues[0]["edge"], invalid) {
		t.Fatal(issues)
	}
}

func TestPublicationDynamicRoutes(t *testing.T) {
	for _, tc := range []struct {
		name        string
		node        Object
		left, right string
	}{
		{"condition", Object{"type": "CONDITION", "condition": Object{"parameterKey": "STAGE", "value": "prod"}}, "TRUE", "FALSE"},
		{"branch", Object{"type": "CONDITION", "branch": Object{"targetFact": "OS", "cases": []any{Object{"id": "linux", "value": "Linux"}}}}, "CASE:linux", "DEFAULT"},
		{"switch", Object{"type": "SWITCH", "switch": Object{"key": "input", "cases": []any{"prod"}}}, "CASE:0", "DEFAULT"},
		{"parallel", Object{"type": "FUNCTION", "operation": "PARALLEL"}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			variable := Object{"key": "STAGE", "value": "dev"}
			c := publicationCanvas(Object{"variables": []any{variable}}, tc.node, Object{})
			c["nodes"] = append(list(c, "nodes"),
				Object{"id": "left", "type": "LOG", "name": "Left", "message": "left"},
				Object{"id": "right", "type": "LOG", "name": "Right", "message": "right"},
				Object{"id": "join", "type": "JOIN", "name": "Merge"})
			left, right := Object{"from": "run", "to": "left"}, Object{"from": "run", "to": "right"}
			if tc.left != "" {
				left["when"], right["when"] = tc.left, tc.right
			}
			c["edges"] = []any{Object{"from": "begin", "to": "run"}, left, right,
				Object{"from": "left", "to": "join"}, Object{"from": "right", "to": "join"}, Object{"from": "join", "to": "finish"}}
			canvas, err := DraftFields(Object{"canvas": c})
			if err != nil {
				t.Fatal(err)
			}
			def, err := CompilePublication(canvas)
			if err != nil || len(list(def, "flows")) != 1 || len(list(list(def, "flows")[0].(Object), "edges")) != 6 {
				t.Fatal(def, err)
			}
			if tc.name == "condition" {
				// Secrets cannot become condition inputs, even when their keys
				// have also been declared on the start node.
				delete(variable, "value")
				variable["credentialId"] = "11111111-2222-4333-8444-555555555555"
				canvas, err = DraftFields(Object{"canvas": c})
				if err != nil {
					t.Fatal(err)
				}
				_, err = CompilePublication(canvas)
				if issues := PublicationIssues(err); len(issues) != 1 || issues[0]["fieldId"] != "parameterKey" {
					t.Fatal(issues)
				}
			}
		})
	}
}

func TestPublicationComparisonLimits(t *testing.T) {
	c := Object{"id": "test", "type": "CONDITION", "condition": Object{"value": "x", "key": nil}}
	sw := Object{"id": "test", "type": "SWITCH", "switch": Object{"cases": []any{"x"}, "key": nil}}
	for _, n := range []Object{c, sw} {
		if invalidAction(n) == "" {
			t.Fatal("published an explicit null comparison key", n)
		}
		delete(publicationMap(n["condition"]), "key")
		delete(publicationMap(n["switch"]), "key")
		if issue := invalidAction(n); issue != "" {
			t.Fatal(issue)
		}
	}
	entry := Object{"id": "rule", "value": strings.Repeat("😀", 250), "label": strings.Repeat("😀", 50)}
	branch := Object{"id": "test", "type": "CONDITION", "branch": Object{"cases": []any{entry}}}
	if issue := invalidAction(branch); issue != "" {
		t.Fatal(issue)
	}
	for _, key := range []string{"label", "value"} {
		old := str(entry, key)
		entry[key] = old + "x"
		if invalidAction(branch) == "" {
			t.Fatal("accepted oversized", key)
		}
		entry[key] = old
	}
	publicationMap(sw["switch"])["cases"] = []any{strings.Repeat("😀", 251)}
	if invalidAction(sw) == "" {
		t.Fatal("accepted oversized switch case")
	}
}

func TestDeploymentVerification(t *testing.T) {
	for _, kind := range []string{"CHECK", "SHELL"} {
		d := Object{"scope": "test", "writeNodeId": "run", "verificationNodeId": "probe"}
		c := publicationCanvas(Object{"deployment": d}, Object{"type": "SHELL", "shell": Object{"command": "deploy"}}, Object{})
		probe := Object{"type": kind, "id": "probe", "name": "probe", "shell": Object{"command": "probe"}}
		c["nodes"] = append(list(c, "nodes"), probe)
		c["edges"] = []any{Object{"from": "begin", "to": "run"}, Object{"from": "run", "to": "probe"}, Object{"from": "probe", "to": "finish"}}
		if _, err := CompilePublication(c); err != nil {
			t.Fatal(kind, err)
		}
		for _, id := range []string{"run", "missing", "finish"} {
			d["verificationNodeId"] = id
			if _, err := CompilePublication(c); err == nil {
				t.Fatal("wrong verification step", id)
			}
		}
		d["verificationNodeId"] = "probe"
		probe["shell"] = Object{"command": "probe", "continueOnFailure": true}
		if _, err := CompilePublication(c); err == nil {
			t.Fatal("allowed verification to continue on failure")
		}
		probe["shell"] = Object{"command": "probe"}
		delete(d, "writeNodeId")
		if _, err := CompilePublication(c); err == nil {
			t.Fatal("no named write")
		}
		if validVerification(Object{"edges": []any{Object{"from": "begin", "to": "run"}, Object{"from": "begin", "to": "probe"}}}, []Object{Object{"id": "run", "type": "SHELL"}, probe}, "run", "probe") {
			t.Fatal("accepted parallel verification")
		}
	}
}
