package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAgentGraphTemplateSelection(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		project, repo, service := uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", project)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'site','https://example.test/site.git',1,1)", repo, project)
		f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'网站','site',1,1)", service, project)
		turn := chatTurn{project: project, text: "帮我发布这个站点"}
		input := func() object {
			return object{"projectId": project, "name": "demo", "buildCommand": "npm run build", "deployCommand": "./release"}
		}
		receipt, err := turn.graphSuggestion(f.q, input(), nil)
		if err != nil || at(receipt, "binding", "repositoryId") != repo || at(receipt, "binding", "serviceId") != service || at(receipt, "definition", "templateAdvice", "id") != "BUILD_DEPLOY" || len(items(at(receipt, "binding", "serverIds"))) != 0 {
			t.Fatalf("single matching project: %v %+v", err, receipt)
		}
		scopes := map[string]proposalScope{project: {conversationScope: conversationScope{RepositoryIDs: []string{}}}}
		hidden, err := turn.graphSuggestion(f.q, input(), scopes)
		if err != nil || strings.Contains(encode(hidden), repo) {
			t.Fatalf("scope: %v %+v", err, hidden)
		}
		f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'other','https://example.test/other.git',1,1)", uuid.NewString(), project)
		choice, err := turn.graphSuggestion(f.q, input(), nil)
		if err != nil || at(choice, "binding", "repositoryId") != "" || !strings.Contains(encode(at(choice, "definition", "templateAdvice", "pending")), "other") {
			t.Fatalf("multiple choices: %v %v", err, choice)
		}
		turn.text = "按内置模板「BUILD_ONLY」为项目 " + project + " 起草执行链。\n画布已选参数 " + encode(object{"repositoryId": repo})
		if _, err = turn.graphSuggestion(f.q, input(), nil); err == nil || !strings.Contains(err.Error(), "冲突") {
			t.Fatal("expanded conflicting template", err)
		}
		a := input()
		delete(a, "deployCommand")
		a["repositoryId"] = uuid.NewString()
		receipt, err = turn.graphSuggestion(f.q, a, nil)
		if err != nil || at(receipt, "binding", "repositoryId") != repo || at(receipt, "definition", "templateAdvice", "id") != "BUILD_ONLY" {
			t.Fatal("lost canvas choice", receipt, err)
		}
		turn.text = "按内置模板「BUILD_ONLY」为项目 " + project + " 起草执行链。\n画布已选参数 " + encode(object{"buildCommand": "echo unexpected"})
		if _, err = turn.graphSuggestion(f.q, a, nil); err == nil {
			t.Fatal("accepted executable canvas metadata")
		}
	})
}

func TestAgentGraphEditOneVersion(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		project, service, frontend, backend, file := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", project)
		f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'站点','site',1,1)", service, project)
		for definition, slug := range map[string]string{frontend: "front", backend: "back", file: "compose"} {
			kind, path := "DOCKER_IMAGE", ""
			if definition == file {
				kind, path = "FILE", "compose.yaml"
			}
			f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,relative_path,created_at,updated_at) values(?,?,?,?,?,'',nullif(?,''),1,1)", definition, project, slug, slug, kind, path)
		}
		fixed := uuid.NewString()
		f.put(t, "insert into artifacts(id,project_id,service_id,artifact_definition_id,artifact_type,storage_type,storage_key,created_at) values(?,?,?,?,'DOCKER_IMAGE','LOCAL_FILE','fixture-only',0)", fixed, project, service, backend)
		inputs := []any{}
		for _, id := range []string{frontend, file, backend} {
			inputs = append(inputs, object{"artifactDefinitionId": id, "source": "RUN_PARAMETER"})
		}
		turn := chatTurn{project: project, text: "手动回滚 Compose 服务"}
		args := object{"projectId": project, "name": "站点回滚", "serviceId": service, "templateId": "HISTORY_DEPLOY", "artifactInputs": inputs, "deployCommand": "./release.sh"}
		turn.text = "手动回滚服务「站点」，使用历史产物「front」和产物「back」"
		inferred, err := turn.graphSuggestion(f.q, object{"name": "按名称回滚", "projectId": project, "deployCommand": "./release.sh", "templateId": "HISTORY_DEPLOY"}, nil)
		if err != nil || at(inferred, "binding", "serviceId") != service || len(items(at(inferred, "definition", "templateAdvice", "parameters", "artifactInputs"))) != 2 {
			t.Fatalf("named history: %v %+v", err, inferred)
		}
		turn.text = "手动回滚 Compose 服务"
		result, err := turn.graphSuggestion(f.q, args, nil)
		if err != nil {
			t.Fatal(err)
		}
		message := uuid.NewString()
		actor := &turn.scope
		actor.Actor, actor.Conversation, actor.Mode, actor.Resources, actor.Access = "u", uuid.NewString(), "READ_ONLY", "[]", "fixture-access"
		f.put(t, "insert into ai_conversations(id,user_id,title,project_id,permission_mode,resources_json,created_at,updated_at) values(?,'u','demo',?,'READ_ONLY','[]',1,1)", actor.Conversation, project)
		content := object{"text": encode(result), "accessKey": actor.Access, "name": draftGraphTool}
		meta := object{"Kind": "tool-receipt-v1", "State": "done", "Tool": draftGraphTool, "Access": actor.Access, "ResourcesHash": tokenHash(actor.Resources), "Mode": actor.Mode}
		if err = f.q.addChatMessage(message, actor.Conversation, "TOOL", content, encode(meta)); err != nil {
			t.Fatal(err)
		}
		turn.text = "基于草稿 " + message + " 只改 artifactInputs " + backend + "，项目 " + project + "，其余不变。请将该项改为已选版本"
		patch := func() object {
			return object{"name": "ignored", "projectId": project, "deployCommand": "echo ignored", "serviceId": uuid.NewString(), "triggers": []any{object{"kind": "API", "name": "ignored"}}, "artifactInputs": []any{object{"artifactDefinitionId": backend, "source": "FIXED", "artifactId": fixed}}}
		}
		next, err := turn.graphSuggestion(f.q, patch(), nil)
		if err != nil {
			t.Fatal(err)
		}
		params := obj(at(next, "definition", "templateAdvice", "parameters"))
		in := items(params["artifactInputs"])
		if len(in) != 3 || encode(in[:2]) != encode(inputs[:2]) || at(in[2], "artifactId") != fixed || params["serviceId"] != service || params["name"] != "站点回滚" || params["deployCommand"] != "./release.sh" || params["triggers"] != nil {
			t.Fatal(encode(params))
		}
		actor.Access = "different"
		if _, err = turn.graphSuggestion(f.q, patch(), nil); err == nil {
			t.Fatal("reused revoked receipt")
		}
		actor.Access = "fixture-access"
		f.put(t, "update services set revision=revision+1 where id=?", service)
		if _, err = turn.graphSuggestion(f.q, patch(), nil); err == nil {
			t.Fatal("reused stale service")
		}
	})
}

func TestAgentGraphSelectedBranchSnapshot(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		project, repo, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", project)
		for i, id := range []string{repo, other} {
			f.put(t, "insert into repositories(id,project_id,name,clone_url,default_branch,created_at,updated_at) values(?,?,?,?,'dev',1,1)", id, project, []string{"web", "api"}[i], "https://example.test/"+id+".git")
		}
		turn := chatTurn{project: project}
		sha := strings.Repeat("a", 40)
		analysis, err := turn.repositoryGrant(f.q, object{"projectId": project, "repositoryId": repo, "branch": "dev"})
		if err != nil {
			t.Fatal(err)
		}
		analysis.sha = sha
		turn.rememberAnalysis(repo, analysis)
		args := object{"projectId": project, "name": "build", "buildCommand": "make"}
		pick := func(locked object) {
			turn.text = "按内置模板「BUILD_ONLY」为项目 " + project + " 起草执行链。\n画布已选参数 " + encode(locked) + "\n检出 dev 分支，只构建。"
		}
		dev := object{"kind": "BRANCH", "value": "dev"}
		selected := object{"repositoryId": repo, "ref": dev}
		pick(selected)
		out, err := turn.graphSuggestion(f.q, args, nil)
		if err != nil {
			t.Fatal("cannot omit the prefilled ref:", err)
		}
		def, _ := parseObject(encode(out["definition"]))
		start := findObject(items(at(def, "canvas", "nodes")), "type", "START")
		src := obj(items(at(start, "start", "sources"))[0])
		chk := findObject(items(def["requirements"]), "kind", "BRANCH")
		if src["repositoryId"] != repo || at(src, "ref", "kind") != "COMMIT" || at(src, "ref", "value") != sha || chk["status"] != "SATISFIED" || chk["commit"] != sha || at(def, "templateAdvice", "parameters", "ref", "value") != sha {
			t.Fatalf("lost branch evidence: %v %v", src, chk)
		}
		pick(object{"repositoryId": other, "additionalSources": []any{selected}})
		out, err = turn.graphSuggestion(f.q, args, nil)
		if err != nil {
			t.Fatal("additional source", err)
		}
		def, _ = parseObject(encode(out["definition"]))
		start = findObject(items(at(def, "canvas", "nodes")), "type", "START")
		src = findObject(items(at(start, "start", "sources")), "repositoryId", repo)
		if at(src, "ref", "kind") != "COMMIT" || at(src, "ref", "value") != sha {
			t.Fatal("cross-repository evidence", src)
		}
		for _, wrong := range []object{{"kind": "BRANCH", "value": "test"}, {"kind": "TAG", "value": "dev"}, {"kind": "COMMIT", "value": strings.Repeat("b", 40)}} {
			pick(object{"repositoryId": repo, "ref": wrong})
			if _, err := turn.graphSuggestion(f.q, args, nil); err == nil || strings.Contains(err.Error(), "省略 ref") {
				t.Errorf("invalid canvas correction: %v %v", wrong, err)
			}
		}
		pick(selected)
		args["triggers"] = []any{object{"kind": "WEBHOOK", "name": "dev", "ref": "refs/heads/dev", "webhookProtocol": "GITEA"}}
		out, err = turn.graphSuggestion(f.q, args, nil)
		if err != nil {
			t.Fatal("webhook", err)
		}
		def, _ = parseObject(encode(out["definition"]))
		start = findObject(items(at(def, "canvas", "nodes")), "type", "START")
		src = obj(items(at(start, "start", "sources"))[0])
		if at(src, "ref", "kind") != "BRANCH" || at(src, "ref", "value") != "dev" || at(items(def["trackedBranches"])[0], "commitSha") != sha {
			t.Fatalf("moving webhook was pinned: %v", src)
		}
		delete(args, "triggers")
		turn.page = object{"kind": "REPOSITORY", "repositoryId": repo, "commitSha": sha}
		if _, err := turn.graphSuggestion(f.q, args, nil); err == nil {
			t.Error("accepted branch on a commit-pinned page")
		}
		turn.page = nil
		turn.text = "创建构建"
		args["repositoryId"], args["ref"] = repo, dev
		if _, err := turn.graphSuggestion(f.q, args, nil); err == nil {
			t.Error("accepted model-supplied floating branch")
		}
		pick(selected)
		f.put(t, "update repositories set updated_at=2 where id=?", repo)
		if _, err := turn.graphSuggestion(f.q, args, nil); err == nil {
			t.Error("ignored repository revision drift")
		}
	})
}
