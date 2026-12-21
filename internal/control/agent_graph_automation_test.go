package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/google/uuid"
)

func TestAgentGraphBranchDrafts(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		pid, a, b := uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", pid)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'web','https://example.test/web.git',1,1),(?,?,'api','https://example.test/api.git',1,1)", a, pid, b, pid)
		turn := chatTurn{project: pid, route: modelRoute{redactions: []string{"test-only-api-key"}}}
		draft := func(in object) (object, error) {
			in["projectId"], in["name"] = pid, "构建"
			args, _ := parseObject(encode(in))
			out, err := turn.graphSuggestion(f.q, args, nil)
			return obj(out["definition"]), err
		}
		if _, err := draft(object{"repositoryId": a, "sourceDotenv": true, "buildCommand": "make"}); err == nil {
			t.Fatal("unexpected dotenv without an explicit request")
		}
		turn.text = "加载源码的 .env 并构建"
		loaded, err := draft(object{"repositoryId": a, "sourceDotenv": true, "buildCommand": "make"})
		if err != nil {
			t.Fatal(err)
		}
		files := items(at(items(at(loaded, "canvas", "nodes"))[0], "start", "environmentEntries"))
		if len(files) != 1 || at(files[0], "sourceId") != "source" || at(files[0], "kind") != "FILE" || at(files[0], "path") != ".env" {
			t.Fatalf("missing dotenv reference %v", files)
		}
		turn.text = "没有历史版本，准备同一批次的历史部署草稿"
		skeleton, err := draft(object{"newArtifacts": []object{
			{"name": "清单", "kind": "FILE", "slug": "manifest", "source": "RUN_PARAMETER", "relativePath": "compose.yaml"},
			{"name": "站点", "kind": "DOCKER_IMAGE", "slug": "site", "source": "RUN_PARAMETER"},
		}, "deployCommand": "test -f \"$VEYOPS_ARTIFACT_MANIFEST\" && test -n \"$VEYOPS_ARTIFACT_SITE\""})
		if err != nil {
			t.Fatal(err)
		}
		staged := items(at(skeleton, "canvas", "nodes"))
		if len(staged) != 3 || len(items(at(staged[0], "start", "artifacts"))) != 2 || len(items(at(staged[2], "finish", "artifacts"))) != 0 || !strings.Contains(encode(skeleton["notes"]), "没有历史版本") {
			t.Fatalf("empty project did not offer history selectors %v", skeleton)
		}
		turn.text = ""
		image := func(slug string) object {
			return object{"kind": "BUILD", "name": "镜像", "directory": slug, "dockerfilePath": "Dockerfile", "imageSlug": slug}
		}
		branches := []object{
			{"name": "前端", "steps": []object{{"kind": "BUILD", "name": "打包", "command": "npm run build"}, image("web")}},
			{"name": "后端", "steps": []object{image("api")}},
		}
		args := object{"repositoryId": a, "additionalSources": []object{{"repositoryId": b}}, "sourceReview": true, "parallel": branches,
			"newArtifacts": []object{{"name": "后端", "slug": "api", "kind": "DOCKER_IMAGE"}, {"name": "前端", "slug": "web", "kind": "DOCKER_IMAGE"}},
			"steps":        []object{{"kind": "CHECK", "name": "验收", "command": "test -e web/dist"}}}
		d, err := draft(args)
		if err != nil {
			t.Fatal(err)
		}
		nodes, edges := items(at(d, "canvas", "nodes")), items(at(d, "canvas", "edges"))
		if len(nodes) != 10 || len(edges) != 10 || len(items(at(nodes[0], "start", "sources"))) != 2 || at(nodes[2], "operation") != "SOURCE_REVIEW" || at(nodes[3], "operation") != "PARALLEL" || at(nodes[7], "operation") != "JOIN" || at(nodes[8], "operation") != "CHECK" {
			t.Fatalf("unexpected topology %v", nodes)
		}
		for _, pair := range [][2]int{{3, 4}, {3, 6}, {4, 5}, {5, 7}, {6, 7}, {7, 8}} {
			found := false
			for _, edge := range edges {
				if at(edge, "from") == at(nodes[pair[0]], "id") && at(edge, "to") == at(nodes[pair[1]], "id") {
					found = true
				}
			}
			if !found {
				t.Errorf("missing branch edge %v", pair)
			}
		}
		outputs := items(at(nodes[9], "finish", "artifacts"))
		if len(outputs) != 2 || at(outputs[0], "buildNodeId") != at(nodes[6], "id") || at(outputs[1], "buildNodeId") != at(nodes[5], "id") {
			t.Error("image producers were not matched by slug")
		}
		condition := object{"parameterKey": "ENV", "defaultValue": "dev", "cases": []object{{"name": "开发", "value": "dev", "command": "echo DEV"}, {"name": "测试", "value": "test", "command": "echo TEST"}}, "fallback": object{"name": "未知", "command": "exit 1"}}
		d, err = draft(object{"condition": condition})
		if err != nil {
			t.Fatal(err)
		}
		nodes = items(at(d, "canvas", "nodes"))
		if len(nodes) != 7 || at(nodes[1], "type") != "CONDITION" || at(nodes[5], "operation") != "JOIN" || len(items(at(nodes[1], "branch", "cases"))) != 2 || findObject(items(at(d, "canvas", "edges")), "when", "DEFAULT") == nil {
			t.Error("missing condition, default or join")
		}
		for k, bad := range map[string]object{
			"duplicate source":         {"repositoryId": a, "additionalSources": []object{{"repositoryId": a}}},
			"missing source":           {"repositoryId": a, "additionalSources": []object{{"repositoryId": uuid.NewString()}}},
			"bad split":                {"parallel": branches[:1]},
			"branch shell":             {"parallel": []object{branches[0], {"name": "bad", "steps": []object{{"kind": "SHELL", "name": "bad", "command": "set -euo pipefail\nmake"}}}}},
			"missing producer":         {"parallel": branches},
			"conflict":                 {"parallel": branches, "condition": condition},
			"unexpected trigger field": {"triggers": []object{{"kind": "API", "name": "api", "enabled": true}}},
			"no credential":            {"triggers": []object{{"kind": "WEBHOOK", "name": "web", "credentialId": uuid.NewString()}}},
			"ambiguous webhook":        {"repositoryId": a, "additionalSources": []object{{"repositoryId": b}}, "triggers": []object{{"kind": "WEBHOOK", "name": "web"}}},
			"invalid cron":             {"triggers": []object{{"kind": "CRON", "name": "cron", "cron": "61 0 * * *"}}},
			"repeated trigger":         {"triggers": []object{{"kind": "API", "name": "a"}, {"kind": "API", "name": "b"}}},
			"unknown output":           {"downstream": []object{{"name": "deploy", "deployCommand": "test -f index", "artifactSlugs": []string{"missing"}}}},
		} {
			bad["deployCommand"] = "echo ok"
			if _, err = draft(bad); err == nil {
				t.Errorf("accepted %s", k)
			}
		}
		tag := object{"name": "发布", "kind": "WEBHOOK", "webhookProtocol": "GITEA", "tagPattern": "SEMVER"}
		build := object{"repositoryId": a, "buildCommand": "make", "triggers": []object{tag}}
		if _, err = draft(build); err == nil {
			t.Error("unrequested tag delivery")
		}
		turn.text = "Git 标签推送时构建，只允许语义化版本"
		got, err := draft(build)
		if err != nil {
			t.Fatal(err)
		}
		rules, _ := got["triggers"].([]object)
		if len(rules) != 1 || at(rules[0], "tagPattern") != "SEMVER" || at(rules[0], "ref") != nil || at(rules[0], "enabled") != false || at(rules[0], "sourceId") != "source" {
			t.Fatal("lost tag approval or created a branch webhook", rules)
		}
		tag["tagPattern"] = "*"
		if _, err = draft(build); err == nil {
			t.Error("broadened a version trigger")
		}
		turn.text = "Git 标签推送时触发，只接受 Rel- 开头的 Git 标签"
		if _, err = draft(build); err == nil {
			t.Error("broadened a literal tag prefix")
		}
		tag["tagPattern"] = "Rel-*"
		if _, err = draft(build); err != nil {
			t.Fatal(err)
		}
		delete(tag, "tagPattern")
		if _, err = draft(build); err == nil {
			t.Error("used a branch instead of a tag")
		}
		turn.text = ""
		turn.page = object{"kind": "REPOSITORY", "repositoryId": a, "commitSha": strings.Repeat("f", 40)}
		if _, err = draft(args); err == nil {
			t.Error("multi-source draft escaped repository scope")
		}
		if _, err = draft(object{"repositoryId": a, "buildCommand": "make", "triggers": []object{{"kind": "WEBHOOK", "name": "web", "ref": "refs/heads/main"}}}); err == nil {
			t.Error("overrode a commit pin")
		}
		turn.page = nil
		f.q.user.Role = "OPERATOR"
		if _, err = draft(object{"deployCommand": "true", "triggers": []object{{"kind": "API", "name": "test"}}}); err == nil {
			t.Error("operator requested admin-only trigger")
		}
		if strings.Contains(encode(agentGraphSchemaFor(false)), "\"triggers\"") {
			t.Fatal("unexpected trigger schema for operator")
		}
	})
}

func TestAgentGraphVersionInput(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		project, service, file, fixed, second := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'web','web','u',0,0)", project)
		f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'site','site',0,0)", service, project)
		f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,relative_path,created_at,updated_at) values(?,?,'binary','app','FILE','','app',0,0),(?,?,'config','config','FILE','','conf',0,0)", file, project, second, project)
		f.put(t, "insert into artifacts(id,project_id,service_id,artifact_definition_id,artifact_type,storage_type,storage_key,created_at) values(?,?,?,?,'FILE','LOCAL_FILE','private-store',0)", fixed, project, service, file)
		turn := chatTurn{project: project, route: modelRoute{redactions: []string{"unit-test-only"}}}
		versions, err := f.q.draftArtifactVersions(project, object{"artifactDefinitionId": file, "artifactId": fixed})
		if err != nil || !strings.Contains(encode(versions), fixed) || strings.Contains(encode(versions), "private-store") {
			t.Fatalf("version lookup: %v %v", versions, err)
		}
		draft := func(inputs []object, rules ...object) (object, error) {
			args := object{"projectId": project, "name": "历史部署", "serviceId": service, "deployCommand": "test -f \"$VEYOPS_ARTIFACT_APP\"", "artifactInputs": inputs}
			if len(rules) > 0 {
				args["triggers"] = rules
			}
			fields, _ := parseObject(encode(args))
			return turn.graphSuggestion(f.q, fields, nil)
		}
		a := object{"artifactDefinitionId": file, "source": "FIXED", "artifactId": fixed}
		b := object{"artifactDefinitionId": second, "source": "RUN_PARAMETER"}
		turn.text = "创建 Compose 历史制品部署链和必要资源，仅手动"
		_, err = turn.graphSuggestion(f.q, object{
			"projectId": project, "name": "回滚", "deployCommand": "test -f \"$MANIFEST_PATH\"",
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "serviceId") || !strings.Contains(err.Error(), "RUN_PARAMETER") {
			t.Fatalf("missing combined service and history feedback: %v", err)
		}
		if out, err := draft([]object{}); err == nil || !strings.Contains(err.Error(), "RUN_PARAMETER") || out != nil {
			t.Fatalf("accepted a retry with only a shell variable: %v %v", out, err)
		}
		receipt, err := draft([]object{a, b})
		turn.text = ""
		if err != nil {
			t.Fatal(err)
		}
		nodes := items(at(receipt, "definition", "canvas", "nodes"))
		if len(nodes) != 3 || len(items(at(nodes[2], "finish", "artifacts"))) != 0 || len(items(at(nodes[0], "start", "artifacts"))) != 2 {
			t.Fatalf("unexpected deploy graph: %v", nodes)
		}
		if _, err = draft([]object{b}, object{"kind": "CRON", "name": "自动", "cron": "* * * * *"}); err == nil {
			t.Error("allowed unattended manual version")
		}
		for _, bad := range []object{
			{"artifactDefinitionId": second, "source": "FIXED", "artifactId": fixed},
			{"artifactDefinitionId": file, "source": "RUN_PARAMETER", "artifactId": fixed},
			{"artifactDefinitionId": file, "source": "FIXED"},
			{"artifactDefinitionId": file, "source": "FIXED", "artifactId": uuid.NewString()},
		} {
			if _, err = draft([]object{bad}); err == nil {
				t.Error("unexpected valid version", bad)
			}
		}
		turn.text = "用同一次历史构建回滚"
		mixed, err := draft([]object{a, b})
		if err != nil || !strings.Contains(encode(mixed["definition"]), "核对所有历史产物") {
			t.Fatalf("manual version review: %v", err)
		}
		other, run := uuid.NewString(), uuid.NewString()
		f.put(t, "insert into artifacts(id,project_id,service_id,artifact_definition_id,artifact_type,storage_type,storage_key,created_at,graph_run_id) values(?,?,?,?,'FILE','LOCAL_FILE','second-store',0,?)", other, project, service, second, run)
		pair := []object{a, {"artifactDefinitionId": second, "source": "FIXED", "artifactId": other}}
		if _, err = draft(pair); err == nil {
			t.Fatal("accepted unknown build provenance")
		}
		f.put(t, "update artifacts set graph_run_id=? where id=?", uuid.NewString(), fixed)
		if _, err = draft(pair); err == nil {
			t.Fatal("accepted versions from different builds")
		}
		turn.text = "选择两个历史版本，不要求同一批次"
		if _, err = draft(pair); err != nil {
			t.Fatal(err)
		}
		turn.text = "选择同一批次的历史版本"
		f.put(t, "update artifacts set graph_run_id=? where id=?", run, fixed)
		same, err := draft(pair)
		if err != nil {
			t.Fatal(err)
		}
		f.put(t, "update artifacts set graph_run_id=? where id=?", uuid.NewString(), other)
		if _, err = f.q.agentGraphGrant(project, ownedConversation{project: project}, obj(same["binding"]), nil); err != errMixedDraftVersions {
			t.Fatalf("lost provenance at review: %v", err)
		}
		turn.text = ""
		// Resolve a unique existing producer, including its registration,
		// and bind the receipt to that precise draft across the review.
		producer, err := turn.graphSuggestion(f.q, object{"projectId": project, "name": "build", "buildCommand": "make", "artifactIds": []any{file}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		producerDef, err := graphdraft.Compile(obj(at(producer, "definition", "canvas")), true)
		if err != nil {
			t.Fatal(err)
		}
		f.put(t, "insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,?,0,0)", project, project, encode(producerDef))
		upstream := object{"source": "UPSTREAM", "artifactDefinitionId": file}
		ref := object{"name": "after build", "kind": "UPSTREAM"}
		linked, err := draft([]object{upstream}, ref)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(encode(linked["binding"]), field(obj(producer["definition"]), "startId")) {
			t.Fatal("missing producer binding")
		}
		if _, err = draft([]object{{"source": "UPSTREAM", "artifactDefinitionId": second}}, ref); err == nil {
			t.Fatal("matched a producer missing the artifact")
		}
		if _, err = draft([]object{upstream}, object{"name": "on failure", "kind": "UPSTREAM", "upstreamStatus": "FAILED"}); err == nil {
			t.Fatal("failed build cannot supply outputs")
		}
		if _, err = draft([]object{upstream, b}, ref); err == nil {
			t.Fatal("auto deploy must not wait for a version selector")
		}
		duplicate, _ := parseObject(encode(producerDef))
		twin, _ := parseObject(encode(items(duplicate["flows"])[0]))
		twin["id"] = "other"
		duplicate["flows"] = append(items(duplicate["flows"]), twin)
		f.put(t, "update execution_graphs set draft_json=? where project_id=?", encode(duplicate), project)
		if _, err = draft([]object{upstream}, ref); err == nil {
			t.Fatal("matched two producers without choosing")
		}
		f.put(t, "update execution_graphs set draft_json=? where project_id=?", encode(object{"flows": []any{}}), project)
		if _, err = f.q.agentGraphGrant(project, ownedConversation{project: project}, obj(linked["binding"]), nil); err != errMissingDraftUpstream {
			t.Errorf("stale upstream survived adoption: %v", err)
		}
		// An unbound producer has a valid native representation. The strict
		// template still requires a real upstream and a success rule.
		standalone := func(withRule bool) object {
			input := object{
				"projectId": project, "name": "deploy", "serviceId": service,
				"deployCommand":  "test -f \"$VEYOPS_ARTIFACT_APP\"",
				"artifactInputs": []any{upstream}, "templateId": "FROM_UPSTREAM",
			}
			if withRule {
				input["triggers"] = []any{object{"name": "upstream", "kind": "UPSTREAM"}}
			}
			return input
		}
		turn.text = "只部署上游产生的文件，不要重新构建。"
		for _, withRule := range []bool{true, false} {
			if _, err = turn.graphSuggestion(f.q, standalone(withRule), nil); err == nil || !strings.Contains(err.Error(), "templateId") || !strings.Contains(err.Error(), "UPSTREAM") {
				t.Errorf("missing actionable native fallback withRule=%v: %v", withRule, err)
			}
		}
		pending := standalone(false)
		delete(pending, "templateId")
		unbound, err := turn.graphSuggestion(f.q, pending, nil)
		if err != nil {
			t.Fatal(err)
		}
		unboundStart := findObject(items(at(unbound, "definition", "canvas", "nodes")), "type", "START")
		refs := items(at(unboundStart, "start", "artifacts"))
		if len(refs) != 1 || at(refs[0], "source") != "UPSTREAM" || at(refs[0], "artifactDefinitionId") != file || len(items(at(unbound, "definition", "triggers"))) != 0 || !strings.Contains(encode(at(unbound, "definition", "notes")), "尚未绑定") {
			t.Error("native fallback must keep the upstream input and note the missing rule")
		}
		turn.text = "按内置模板「FROM_UPSTREAM」为项目 " + project + " 起草执行链。"
		for _, withRule := range []bool{true, false} {
			if _, err = turn.graphSuggestion(f.q, standalone(withRule), nil); err == nil || !strings.Contains(err.Error(), "画布") || strings.Contains(err.Error(), "省略 templateId") {
				t.Errorf("dropped an explicit template selection withRule=%v: %v", withRule, err)
			}
		}
		turn.text = ""
		f.put(t, "update artifacts set pruned_at=123 where id=?", fixed)
		if _, err = f.q.agentGraphGrant(project, ownedConversation{project: project}, obj(receipt["binding"]), nil); err != errMissingDraftVersion {
			t.Errorf("stale version survived adoption: %v", err)
		}
		if _, err = draft([]object{a}); err == nil {
			t.Error("accepted pruned version")
		}
	})
}
