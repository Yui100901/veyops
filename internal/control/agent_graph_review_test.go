package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestAgentGraphReviewAndRepair(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		project, cred, repo, artifact := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", project)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'site','https://example.test/site.git',1,1)", repo, project)
		f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,created_at,updated_at) values(?,?,'site','site','DOCKER_IMAGE','',1,1)", artifact, project)
		f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'ssh','SSH_PASSWORD','x','hidden-nonce','x','u',0,0)", cred)
		a, b, c := uuid.NewString(), uuid.NewString(), uuid.NewString()
		for name, id := range map[string]string{"A": a, "B": b, "C": c} {
			f.put(t, "insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,?,?,'ops',?,'fp',0,0)", id, name, id+".invalid", cred)
		}
		turn := chatTurn{project: project, text: "只在构建机 A 构建，成功后把镜像部署到 B、C，不能在目标机重新构建。"}
		command := "test -n \"$VEYOPS_ARTIFACT_SITE\""
		draft := func(args object) object {
			t.Helper()
			in, _ := parseObject(encode(args))
			out, err := turn.graphSuggestion(f.q, in, nil)
			if err != nil {
				t.Fatal(err)
			}
			receipt, _ := parseObject(encode(out))
			return receipt
		}
		missing := draft(object{"name": "demo", "projectId": project, "repositoryId": repo, "serverIds": []string{a}, "dockerfilePath": "Dockerfile", "imageSlug": "site", "artifactIds": []string{artifact}, "downstream": []object{{"name": "deploy", "serverIds": []string{b}, "artifactSlugs": []string{"site"}, "deployCommand": command}}})
		checks := items(at(missing, "definition", "requirements"))
		if len(checks) != 6 || findObject(checks, "status", "MISSING")["scope"] != "部署入口" || findObject(checks, "kind", "UPSTREAM_SUCCESS")["status"] != "SATISFIED" {
			t.Fatalf("checks %s", encode(checks))
		}
		repair := nextDraftRepair(missing)
		if repair == nil || !slices.Equal(repair.fields, []string{"downstream"}) {
			t.Fatal("missing targeted correction", repair)
		}
		turn.draftRepair = repair
		fixed := draft(object{"projectId": project, "name": "unrelated", "buildCommand": "echo changed", "downstream": []object{{"name": "wrong", "serverIds": []string{c, b}, "deployCommand": "echo changed"}}})
		def := obj(fixed["definition"])
		if strings.Contains(encode(def), "echo changed") || !strings.Contains(encode(def), "VEYOPS_ARTIFACT_SITE") || findObject(items(def["requirements"]), "status", "MISSING") != nil {
			t.Fatal("unrelated mutation or missing target", def)
		}
		if _, err := f.q.recheckDraft(project, def, obj(def["canvas"]), obj(fixed["binding"])); err != nil {
			t.Fatal(err)
		}
		for name, mutate := range map[string]func(start, rule, shell object){
			"drop host":      func(s, r, n object) { obj(at(s, "start", "execution"))["serverIds"] = []any{b} },
			"wrong side":     func(s, r, n object) { obj(at(s, "start", "execution"))["serverIds"] = []any{a} },
			"failure":        func(s, r, n object) { r["upstreamStatus"] = "FAILED" },
			"wrong producer": func(s, r, n object) { r["upstreamFlowId"] = s["id"] },
			"current":        func(s, r, n object) { obj(items(at(s, "start", "artifacts"))[0])["source"] = "CURRENT" },
			"rebuild":        func(s, r, n object) { n["operation"] = "BUILD" },
			"rebuild shell":  func(s, r, n object) { obj(n["shell"])["command"] = "docker build ." },
			"latest":         func(s, r, n object) { obj(n["shell"])["command"] = "docker run app:latest" },
		} {
			d, _ := parseObject(encode(def))
			nodes := items(at(d, "canvas", "nodes"))
			rule := obj(items(d["triggers"])[0])
			mutate(findObject(nodes, "id", field(rule, "flowId")), rule, findObject(nodes, "operation", "SHELL"))
			if _, err := f.q.recheckDraft(project, d, obj(d["canvas"]), obj(fixed["binding"])); err == nil {
				t.Errorf("missed %s", name)
			}
		}
	})
}

func TestAgentGraphSharedImageAcrossConsumers(t *testing.T) {
	criteria := draftTextCriteria("A 构建成功后 B、C 部署同一个镜像")
	idx := slices.IndexFunc(criteria, func(c draftCriterion) bool { return c.Kind == "UPSTREAM_IMAGE" && c.Shared })
	if idx < 0 {
		t.Fatalf("lost common image requirement: %+v", criteria)
	}
	artifact := func(id string) object { return object{"artifactDefinitionId": id, "source": "UPSTREAM"} }
	consumer := func(id, image string) object {
		return object{"id": id, "start": object{"artifacts": []any{artifact(image)}}}
	}
	r := draftReview{
		starts:      []object{{"id": "A"}, consumer("B", "web"), consumer("C", "api")},
		definitions: map[string]object{"web": {"kind": "DOCKER_IMAGE"}, "api": {"kind": "DOCKER_IMAGE"}},
		outputs:     []any{artifact("web"), artifact("api")},
		rules: []object{
			{"flowId": "B", "kind": "UPSTREAM", "upstreamFlowId": "A", "upstreamStatus": "SUCCESS"},
			{"flowId": "C", "kind": "UPSTREAM", "upstreamFlowId": "A", "upstreamStatus": "SUCCESS"},
		},
	}
	check := func(status string) {
		t.Helper()
		if got := r.check(criteria[idx]); got.Status != status {
			t.Fatalf("want %s, got %+v", status, got)
		}
	}
	check("MISSING")
	r.starts[2] = consumer("C", "web")
	check("SATISFIED")
	r.rules[1]["upstreamFlowId"] = "other"
	check("MISSING")
}

func TestAgentGraphNativeReview(t *testing.T) {
	turn := chatTurn{text: "A 构建成功后 B、C 部署同一镜像"}
	targets := requestedDraftHosts(turn.text)
	if !slices.Equal(targets.build.names, []string{"A"}) || !slices.Equal(targets.deploy.names, []string{"B", "C"}) {
		t.Fatal(targets)
	}
	var g agentFlow
	start := g.add("START", "entry")
	split := g.add("PARALLEL", "anything")
	lanes := make([]draftLane, 2)
	for i := range lanes {
		lanes[i].flow.add("BUILD", "renamed")
	}
	g.join(split, lanes)
	g.add("CHECK", "verify")
	deploy := g.add("SHELL", "ship")
	g.add("END", "finish")
	canvas, _ := g.canvas()
	criteria := draftTextCriteria("前后端并行构建后汇合，检查通过后部署")
	check := func(canvas object) []draftCheck {
		return newDraftReview(canvas, nil, nil, nil, []string{field(deploy, "id")}).inspect(criteria)
	}
	for _, c := range check(canvas) {
		if c.Status != "SATISFIED" {
			t.Fatal(c)
		}
	}
	canvas["edges"] = append(items(canvas["edges"]), object{"from": start["id"], "to": deploy["id"]})
	for _, c := range check(canvas) {
		if c.Status != "MISSING" {
			t.Error("accepted bypass", c)
		}
	}
	review := newDraftReview(canvas, []object{{"flowId": start["id"], "kind": "WEBHOOK", "tagPattern": "*"}}, nil, nil, nil)
	for _, text := range []string{"仅手动", "仅 release-* 标签推送触发"} {
		if c := review.inspect(draftTextCriteria(text)); len(c) != 1 || c[0].Status != "MISSING" {
			t.Error("scope expanded", c)
		}
	}
}

func TestAgentGraphSequentialRelease(t *testing.T) {
	var graph agentFlow
	graph.add("START", "start")
	graph.add("BUILD", "prepare")
	d := graph.add("SHELL", "finish")
	graph.add("END", "done")
	canvas, _ := graph.canvas()
	checks := newDraftReview(canvas, nil, nil, nil, []string{field(d, "id")}).inspect(draftTextCriteria("构建成功后部署"))
	if len(checks) != 1 || checks[0].Status != "SATISFIED" {
		t.Fatal("single flow should be sufficient", checks)
	}
}

func TestAgentGraphComposeReview(t *testing.T) {
	criteria := draftTextCriteria("仅手动回滚，使用同一次构建的一份 Compose 清单和两个镜像")
	implicit := draftTextCriteria("同一构建的 Compose 清单和两份镜像")
	if !slices.ContainsFunc(implicit, func(c draftCriterion) bool { return c.Match == "MANIFEST" }) {
		t.Error("lost unnumbered Compose manifest")
	}
	var g agentFlow
	s := g.add("START", "demo")
	g.add("END", "done")
	defs := map[string]object{"doc": {"kind": "FILE", "relative_path": "compose.yml"}, "a": {"kind": "DOCKER_IMAGE"}, "b": {"kind": "DOCKER_IMAGE"}}
	var inputs []object
	review := func() []draftCheck {
		s["start"] = object{"artifacts": inputs}
		canvas, _ := g.canvas()
		return newDraftReview(canvas, nil, defs, nil, nil).inspect(criteria)
	}
	for _, id := range []string{"doc", "a", "b"} {
		inputs = append(inputs, object{"artifactDefinitionId": id, "source": "RUN_PARAMETER"})
	}
	for _, c := range review() {
		if c.Kind == "SAME_RUN" && c.Status != "PENDING" || c.Kind != "SAME_RUN" && c.Status != "SATISFIED" {
			t.Error(c)
		}
	}
	inputs = inputs[:2]
	if !slices.ContainsFunc(review(), func(c draftCheck) bool { return c.Match == "DOCKER_IMAGE" && c.Status == "MISSING" }) {
		t.Error("missing second image not detected")
	}
	inputs = []object{{"artifactDefinitionId": "fake", "source": "CURRENT"}}
	if !slices.ContainsFunc(review(), func(c draftCheck) bool { return c.Kind == "HISTORY" && c.Status == "MISSING" }) {
		t.Error("current accepted as history")
	}
}

func TestAgentGraphReviewChat(t *testing.T) {
	entry := os.Getenv("VEYOPS_TEST_AGENT_ENTRY")
	if entry == "" {
		t.Skip("set VEYOPS_TEST_AGENT_ENTRY to the compiled optional Agent")
	}
	t.Setenv("VEYOPS_AI_AGENT_ENTRY", entry)
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		project, repo := uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", project)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'site','https://example.test/site.git',1,1)", repo, project)
		var calls atomic.Int32
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var input struct{ Messages, Tools []object }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
				return
			}
			n := calls.Add(1)
			args := object{"name": "original", "projectId": project, "repositoryId": repo, "buildCommand": "make"}
			if n == 2 {
				if len(input.Tools) != 1 || at(input.Tools[0], "function", "name") != draftGraphTool || !strings.Contains(encode(input.Messages), "MISSING") {
					t.Error("unrestricted or uninformed correction")
				}
				args = object{"projectId": project, "name": "ignored", "ref": object{"kind": "BRANCH", "value": "release"}, "buildCommand": "echo unwanted"}
			} else if n != 1 {
				t.Error("unexpected extra round")
				return
			}
			call := object{"id": uuid.NewString(), "type": "function", "function": object{"name": draftGraphTool, "arguments": encode(args)}}
			_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": object{"tool_calls": []object{call}}}}})
		}))
		defer model.Close()
		f.post(t, "providers", object{"name": "provider", "model": "fixture", "baseUrl": model.URL + "/v1", "apiKey": "test-fixture-key", "enabled": true, "timeoutSeconds": 10}, 201)
		c := f.post(t, "conversations", object{"title": "review", "mode": "READ_ONLY"}, 201)
		input := object{"message": "起草 release 分支的构建，仅手动", "conversationId": c["id"], "runId": uuid.NewString()}
		reply := f.post(t, "chat", input, 201)
		f.post(t, "chat", input, 201)
		if calls.Load() != 2 || !strings.Contains(field(reply, "message"), "修正后的草稿") {
			t.Fatalf("wrong retry count or response, calls=%d, message=%s", calls.Load(), field(reply, "message"))
		}
		rows, err := f.q.rows("select content_json from ai_messages where conversation_id=? and role='TOOL' order by created_at", c["id"])
		if err != nil || len(rows) != 2 {
			t.Fatal("missing receipts", err)
		}
		for i, row := range rows {
			data, _ := parseObject(row["content_json"])
			receipt, _ := parseObject(data["text"])
			def := obj(receipt["definition"])
			branch := findObject(items(def["requirements"]), "kind", "BRANCH")
			if branch["status"] != []string{"MISSING", "SATISFIED"}[i] || at(def, "templateAdvice", "parameters", "buildCommand") != "make" {
				t.Fatalf("unexpected receipt %d %s", i, encode(def))
			}
		}
	})
}

func TestAgentGraphPostDeployChecks(t *testing.T) {
	const kind = "CHECK_AFTER_DEPLOY"
	for _, s := range []string{"部署后验证首页", "不要单独的后置检查", "检查通过后部署", "先检查，再部署", "部署后单独运行清理命令"} {
		if slices.ContainsFunc(draftTextCriteria(s), func(c draftCriterion) bool { return c.Kind == kind }) {
			t.Fatalf("unexpected independent check in %q", s)
		}
	}
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		p, id := uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", p)
		f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,relative_path,created_at,updated_at) values(?,?,'site','site','DIRECTORY','','dist',1,1)", id, p)
		turn := chatTurn{project: p, text: "手动选择历史产物部署，将验证首页设为单独的后置步骤。"}
		args := object{"projectId": p, "name": "site", "templateId": "HISTORY_DEPLOY", "artifactInputs": []any{object{"artifactDefinitionId": id, "source": "RUN_PARAMETER"}}, "deployCommand": "./release.sh"}
		inspect := func(want string) object {
			t.Helper()
			out, err := turn.graphSuggestion(f.q, args, nil)
			if err != nil {
				t.Fatal(err)
			}
			rec, _ := parseObject(encode(out))
			chk := findObject(items(at(rec, "definition", "requirements")), "kind", kind)
			if chk["status"] != want {
				t.Fatalf("want %s, got %v", want, chk)
			}
			return rec
		}
		missing := inspect("MISSING")
		if plan := nextDraftRepair(missing); plan == nil || !slices.Contains(plan.fields, "postDeployChecks") {
			t.Fatal("missing repair field")
		}
		args["steps"] = []any{object{"kind": "CHECK", "name": "后置检查", "command": "./before.sh"}}
		inspect("MISSING")
		args["postDeployChecks"] = []any{object{"name": "访问站点", "command": "./check.sh", "directory": "checks"}}
		rec := inspect("SATISFIED")
		canvas := obj(at(rec, "definition", "canvas"))
		nodes := items(canvas["nodes"])
		if len(nodes) != 5 || at(nodes[2], "operation") != "SHELL" || at(nodes[3], "operation") != "CHECK" || at(nodes[3], "shell", "directory") != "checks" || at(items(at(nodes[0], "start", "artifacts"))[0], "source") != "RUN_PARAMETER" {
			t.Fatal("incorrect order or history binding")
		}
		if _, err := f.q.recheckDraft(p, obj(rec["definition"]), canvas, obj(rec["binding"])); err != nil {
			t.Fatal(err)
		}
		canvas["edges"] = append(items(canvas["edges"]), object{"from": at(nodes[2], "id"), "to": at(nodes[4], "id")})
		if _, err := f.q.recheckDraft(p, obj(rec["definition"]), canvas, obj(rec["binding"])); err == nil {
			t.Error("accepted bypass of the required check")
		}
		for _, v := range []any{"echo", []any{object{"name": "x", "command": "if true; then"}}, []any{object{"name": "x", "command": "true", "directory": "../outside"}}, []any{object{"name": "x", "command": "true", "kind": "BUILD"}}} {
			args["postDeployChecks"] = v
			if _, err := turn.graphSuggestion(f.q, args, nil); err == nil {
				t.Errorf("invalid check %v", v)
			}
		}
		checks := []any{object{"name": "probe", "command": "./probe.sh"}}
		args = object{"projectId": p, "name": "build", "buildCommand": "make", "artifactIds": []any{id}, "postDeployChecks": checks}
		if _, err := turn.graphSuggestion(f.q, args, nil); err == nil {
			t.Fatal("missing deploy command")
		}
		delete(args, "postDeployChecks")
		turn.text = "上游成功后自动分发，下游部署后独立检查站点。"
		child := func(name string) object {
			return object{"name": name, "deployCommand": "./deploy", "artifactSlugs": []any{"site"}}
		}
		b, c := child("B"), child("C")
		args["downstream"] = []any{b, c}
		b["postDeployChecks"] = checks
		plan := nextDraftRepair(inspect("MISSING"))
		if plan == nil || !slices.Contains(plan.fields, "downstream") || !strings.Contains(plan.instruction(), "postDeployChecks") {
			t.Fatal("missing downstream repair field")
		}
		if err := plan.patch(object{"projectId": p, "downstream": []any{b}}); err == nil {
			t.Fatal("repair dropped a deployment")
		}
		if err := plan.patch(object{"projectId": p, "downstream": []any{c, b}}); err == nil {
			t.Fatal("repair reordered deployments")
		}
		other := []any{object{"name": "other", "command": "./other.sh"}}
		args = object{"projectId": p, "downstream": []any{
			object{"postDeployChecks": other},
			object{"deployCommand": "./changed", "serverIds": []any{"unrelated"}, "postDeployChecks": other},
		}}
		if err := plan.patch(args); err != nil {
			t.Fatal(err)
		}
		children := items(args["downstream"])
		if encode(at(children[0], "postDeployChecks")) != encode(checks) || encode(at(children[1], "postDeployChecks")) != encode(other) ||
			at(children[1], "deployCommand") != "./deploy" || at(children[1], "serverIds") != nil {
			t.Fatal("repair changed verified fields or skipped a missing check")
		}
		inspect("SATISFIED")
	})
}

func TestAgentGraphPreBuildChecks(t *testing.T) {
	const kind = "CHECK_BEFORE_BUILD"
	for _, text := range []string{"仅构建后独立检查", "无需在构建前单独检查文件", "先建独立检查节点，不需要构建", "先检查，再部署", "构建前执行脚本"} {
		if slices.ContainsFunc(draftTextCriteria(text), func(c draftCriterion) bool { return c.Kind == kind }) {
			t.Errorf("unexpected pre-build check in %q", text)
		}
	}
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		p := uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", p)
		turn := chatTurn{project: p, text: "先建独立检查节点验证 README.md 非空。构建目录，部署后单独检查首页。"}
		args := object{"projectId": p, "name": "site", "buildCommand": "make", "deployCommand": "./release.sh", "postDeployChecks": []any{object{"name": "首页", "command": "./check.sh"}}}
		inspect := func(want string) object {
			t.Helper()
			out, err := turn.graphSuggestion(f.q, args, nil)
			if err != nil {
				t.Fatal(err)
			}
			rec, _ := parseObject(encode(out))
			checks := items(at(rec, "definition", "requirements"))
			if findObject(checks, "kind", kind)["status"] != want || findObject(checks, "kind", "CHECK_AFTER_DEPLOY")["status"] != "SATISFIED" {
				t.Fatalf("check order: want %s, got %v", want, checks)
			}
			return rec
		}
		args["steps"] = []any{object{"kind": "CHECK", "name": "构建前检查", "command": "test -s README.md"}}
		if plan := nextDraftRepair(inspect("MISSING")); plan == nil || !slices.Contains(plan.fields, "preBuildChecks") {
			t.Fatal("missing repair field")
		}
		repo := uuid.NewString()
		f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'site','https://example.test/site.git',1,1)", repo, p)
		const prompt = "检出仓库，加载 .env，先用独立节点验证两个文件，再构建、部署，最后做独立后置检查。"
		turn.text = "按内置模板「BUILD_DEPLOY」为项目 " + p + " 起草执行链。\n画布已选参数 " + encode(object{"repositoryId": repo}) + "\n" + prompt
		args["sourceDotenv"] = true
		if rec := inspect("MISSING"); findObject(items(at(rec, "definition", "requirements")), "kind", "ARTIFACT_KIND") != nil {
			t.Fatal("preflight files became required outputs")
		}
		delete(args, "steps")
		args["preBuildChecks"] = []any{object{"name": "检查文件", "command": "test -s README.md && test -s package.json"}}
		rec := inspect("SATISFIED")
		canvas := obj(at(rec, "definition", "canvas"))
		nodes := items(canvas["nodes"])
		if at(rec, "definition", "templateAdvice", "id") != "BUILD_DEPLOY" || at(rec, "binding", "repositoryId") != repo {
			t.Fatal("lost selected template or repository")
		}
		files := items(at(nodes[0], "start", "environmentEntries"))
		if len(files) != 1 || at(files[0], "path") != ".env" || at(files[0], "sourceId") != "source" {
			t.Fatal("lost selected dotenv input")
		}
		if _, err := f.q.recheckDraft(p, obj(rec["definition"]), canvas, obj(rec["binding"])); err != nil {
			t.Fatal(err)
		}
		if len(nodes) != 7 || at(nodes[1], "operation") != "CHECKOUT" || at(nodes[2], "operation") != "CHECK" ||
			at(nodes[3], "operation") != "BUILD" || at(nodes[4], "operation") != "SHELL" || at(nodes[5], "operation") != "CHECK" {
			t.Fatal("unexpected pre/post sequence")
		}
		canvas["edges"] = append(items(canvas["edges"]), object{"from": at(nodes[1], "id"), "to": at(nodes[3], "id")})
		if _, err := f.q.recheckDraft(p, obj(rec["definition"]), canvas, obj(rec["binding"])); err == nil {
			t.Error("accepted preflight bypass")
		}
		turn.text = prompt
		args["repositoryId"] = repo
		delete(args, "buildCommand")
		if _, err := turn.graphSuggestion(f.q, args, nil); err == nil {
			t.Fatal("standalone preflight without any build")
		}
		delete(args, "preBuildChecks")
		args["steps"] = []any{object{"kind": "CHECK", "name": "验证", "command": "test -s README.md"}, object{"kind": "BUILD", "name": "生成目录", "command": "make"}}
		inspect("SATISFIED")
	})
}

func TestAgentGraphCheckWording(t *testing.T) {
	for _, tc := range []struct {
		text          string
		before, after bool
		artifact      string
	}{
		{"在构建前用单独的节点检查配置，部署后用独立节点验证首页。", true, true, ""},
		{"先用独立节点验证两个文件，再构建并登记一个目录。", true, false, "DIRECTORY:1"},
		{"先用独立节点检查两个文件，再构建并登记三个文件。", true, false, "FILE:3"},
		{"构建前检查配置，部署后验证首页。", false, false, ""},
		{"先用独立节点验证两个文件，接着构建和部署，最后做独立后置检查。", true, true, ""},
		{"先用独立节点检查两个文件，随后构建并登记一个目录。", true, false, "DIRECTORY:1"},
		{"只检查两个文件是否非空，不生成产物。", false, false, ""},
		{"使用上游的两个文件，部署后检查两个文件是否非空。", false, false, "FILE:2"},
		{"构建前用独立节点验证配置，不要在部署后添加独立后置检查。", true, false, ""},
		{"不用在部署后添加独立后置检查。上线后用单独的节点探活。", false, true, ""},
		{"不要在构建前用独立节点检查，也不需要在部署后用独立节点验证。", false, false, ""},
		{"使用上游的两个镜像，部署后用单独的节点探活。", false, true, "DOCKER_IMAGE:2"},
	} {
		var before, after bool
		var artifacts []string
		for _, c := range draftTextCriteria(tc.text) {
			switch c.Kind {
			case "CHECK_BEFORE_BUILD":
				before = true
			case "CHECK_AFTER_DEPLOY":
				after = true
			case "ARTIFACT_KIND":
				artifacts = append(artifacts, fmt.Sprintf("%s:%d", c.Match, c.Count))
			}
		}
		if before != tc.before || after != tc.after || strings.Join(artifacts, ",") != tc.artifact {
			t.Errorf("%q: before=%t, after=%t, artifacts=%v", tc.text, before, after, artifacts)
		}
	}
}
