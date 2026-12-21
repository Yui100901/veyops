package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAgentGraphNamedTarget(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		project, cred := uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", project)
		f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'ssh','SSH_PASSWORD','x','hidden-nonce','x','u',0,0)", cred)
		add := func(name string) string {
			id := uuid.NewString()
			f.put(t, "insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,?,?,'ops',?,'fp',0,0)", id, name, id+".invalid", cred)
			return id
		}
		id, other := add("build-01"), add("build-010")
		qa := add("qa worker-a")
		generate := func(prompt string, scopes map[string]proposalScope, ids ...any) object {
			t.Helper()
			turn := chatTurn{project: project, text: prompt}
			args := object{"name": "build", "projectId": project, "serverIds": append([]any{}, ids...), "buildCommand": "make"}
			out, err := turn.graphSuggestion(f.q, args, scopes)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(encode(out), "hidden-nonce") || strings.Contains(encode(out), ".invalid") {
				t.Fatal("leaked target")
			}
			return out
		}
		negativeCheck := "从仓库检出 test 分支，在 qa worker-a 构建 demo-dist 并登记目录，用本次产物部署到 Test 环境。不要在构建前用独立节点检查，也不需要在部署后用独立节点验证。"
		out := generate(negativeCheck, nil)
		if encode(at(out, "binding", "serverIds")) != encode([]string{qa}) || encode(at(items(at(out, "definition", "canvas", "nodes"))[0], "start", "execution", "serverIds")) != encode([]string{qa}) {
			t.Error("stage opt-out lost the explicitly named build host")
		}
		checked := false
		checks, _ := at(out, "definition", "requirements").([]draftCheck)
		for _, check := range checks {
			if check.Kind == "SERVERS" && check.Scope == "主入口" && check.Status == "SATISFIED" {
				checked = true
			}
		}
		if !checked {
			t.Error("missing build host review")
		}
		for _, prompt := range []string{
			"在 build-01 构建 demo-dist", "在 build-01 打包，不要在部署后添加独立检查",
			"在 build-01 上构建，不要在构建前用独立节点检查",
			"请在 build-01 上检出并构建", "在服务器「build-01」上轮询", "在build-01上构建",
			"在 build-01 检出 dev 分支", "在 build-01 每分钟按 Asia/Shanghai 轮询测试仓库 stable 分支",
			"在 build-01 上从 repo 检出 dev 分支", "在 build-01上每隔 5 分钟轮询测试仓库",
			"用 build-01 检出 dev 分支", "请使用 build-01 检出 dev 分支", "在 build-01 使用项目仓库 main 分支",
			"build-01 上开始节点设置变量", "在 build-01 上开始节点定义变量",
			"【条件判断】build-01 上开始节点定义变量", "[demo] 在 build-01 上开始节点定义变量",
		} {
			out := generate(prompt, nil)
			start := obj(items(at(out, "definition", "canvas", "nodes"))[0])
			if encode(at(start, "start", "execution", "serverIds")) != encode([]string{id}) || encode(at(out, "binding", "serverIds")) != encode([]string{id}) {
				t.Errorf("missing exact target for %s", prompt)
			}
			before := out["resourceKey"]
			f.put(t, "update servers set host_key_fingerprint=? where id=?", uuid.NewString(), id)
			grant, err := f.q.agentGraphGrant(project, ownedConversation{project: project}, obj(out["binding"]), nil)
			if err != nil || grant.key == before {
				t.Fatal("target revision not pinned", err)
			}
		}
		for _, prompt := range []string{
			"不要在 build-01 每分钟轮询仓库", "例如在 build-01 检出", "运行时选择服务器，在 build-01 轮询仓库",
			"不要在 build-01 上构建", "在 build 上检出", "只在测试环境构建", "例如在 build-01 上构建",
			"运行时选择服务器，在 build-01 上构建", "分别生成两条执行链，在 build-01 上构建", "在 build-01 上构建，在 build-010 上部署",
			"不要用 build-01 检出", "例如用 build-01 检出", "在仓库 build-01 检出", "用 build 检出",
			"不要在 build-01 构建 demo-dist", "不需要在 build-01 构建", "在 build-01 构建，运行时选择服务器",
			"在 build-01 构建，在 build-010 打包", "不要在构建前检查，禁止在 build-01 构建",
		} {
			if out := generate(prompt, nil); len(items(at(out, "binding", "serverIds"))) != 0 {
				t.Errorf("unexpected inference for %s", prompt)
			}
		}
		for _, key := range []string{"", project} {
			scopes := map[string]proposalScope{key: {conversationScope: conversationScope{ServerIDs: []string{other}}}}
			for _, prompt := range []string{"在 build-01 上检出", "在 build-01 每分钟按 Asia/Shanghai 轮询仓库"} {
				if out := generate(prompt, scopes); strings.Contains(encode(out), id) || strings.Contains(encode(out), "build-01") {
					t.Error("leaked restricted server")
				}
			}
		}
		turn := chatTurn{project: project, text: "不要在 build-01 上构建"}
		if _, err := turn.graphSuggestion(f.q, object{"name": "build", "projectId": project, "serverIds": []any{id}, "buildCommand": "make"}, nil); err == nil {
			t.Error("model supplied an explicitly excluded build server")
		}
		turn.text = "不要用 build-01 检出"
		if _, err := turn.graphSuggestion(f.q, object{"name": "build", "projectId": project, "serverIds": []any{id}, "buildCommand": "make"}, nil); err == nil {
			t.Error("model supplied an explicitly excluded checkout host")
		}
		turn.text = "不需要在 build-01 构建 demo-dist"
		if _, err := turn.graphSuggestion(f.q, object{"name": "build", "projectId": project, "serverIds": []any{id}, "buildCommand": "make"}, nil); err == nil {
			t.Error("model supplied an excluded short-form build host")
		}
		generate("不要在 build-01 上构建，请在 build-010 上构建", nil, other)
		grant := graphGrant{serverNames: map[string]string{id: "build-01", other: "build-010"}}
		args := object{"downstream": []any{object{"serverIds": []any{id}}}}
		if grant.checkExcludedHosts("禁止部署到服务器「build-01」", args, []string{other}) == nil || grant.checkExcludedHosts("不要在 build-01 上构建", args, []string{other}) != nil {
			t.Error("excluded hosts must be checked in their own stage")
		}
		if grant.checkExcludedHosts("分别部署到 build-01、build-010", args, []string{other}) != nil || grant.checkExcludedHosts("别部署到 build-01", args, []string{other}) == nil {
			t.Error("confused distribution with a prohibition")
		}
		destination := chatTurn{project: project, text: "仅部署，在 build-01 部署到用户目录的测试站点。"}
		deploy := object{"projectId": project, "deployCommand": "test -f index.html"}
		hosts, err := destination.resolveDraftHosts(f.q, deploy, nil)
		if err != nil {
			t.Fatal(err)
		}
		filled, err := hosts.fillSingle(deploy, nil)
		if err != nil || len(filled) != 1 || filled[0] != id {
			t.Errorf("wrong deploy host %v, %v", filled, err)
		}
		for _, blocked := range []map[string]proposalScope{
			{project: {conversationScope: conversationScope{ServerIDs: []string{other}}}},
			{"": {conversationScope: conversationScope{ServerIDs: []string{other}}}},
		} {
			resolved, err := destination.resolveDraftHosts(f.q, deploy, blocked)
			if err != nil || len(resolved.deploy.ids) != 0 {
				t.Error("used an unauthorized deployment host")
			}
		}
		add("build-01")
		hosts, err = destination.resolveDraftHosts(f.q, deploy, nil)
		if err != nil || len(hosts.deploy.ids) != 0 {
			t.Error("used an ambiguous deployment host")
		}
		for _, prompt := range []string{"在 build-01 上检出", "在 build 上构建", "发布到测试环境", "运行时选择服务器"} {
			turn := chatTurn{project: project, text: prompt}
			args := object{"name": "build", "projectId": project, "serverIds": []any{other}, "buildCommand": "make"}
			if _, err := turn.graphSuggestion(f.q, args, nil); err == nil {
				t.Errorf("accepted guessed target for %s", prompt)
			}
		}
		if out := generate("在 build-01 上构建", nil); len(items(at(out, "binding", "serverIds"))) != 0 {
			t.Fatal("ambiguous name selected")
		}
	})
}

func TestAgentGraphHostContext(t *testing.T) {
	for _, s := range []string{"在 backend 构建 Dockerfile", "在 web-dist 构建 Dockerfile", "在 frontend 用 Dockerfile 构建 web", "在 main 构建目录里检查", "在 repo 中 构建"} {
		if got := requestedDraftHosts(s).build.names; len(got) != 0 {
			t.Errorf("treated a source location as a host for %q: %v", s, got)
		}
	}
	if got := requestedDraftHosts("在 qa worker-a 检出 main。再在 frontend 构建 Dockerfile，再在 backend 构建 Dockerfile。"); strings.Join(got.build.names, "|") != "qa worker-a" {
		t.Errorf("directory shadowed the checkout host: %+v", got)
	}
	if got := requestedDraftHosts("在 qa worker-b 构建成功后，qa worker-c 部署。"); strings.Join(got.build.names, "|") != "qa worker-b" || strings.Join(got.deploy.names, "|") != "qa worker-c" {
		t.Errorf("lost a named target from a build/deploy pair: %+v", got)
	}
	for _, s := range []string{"在 dev 分支 构建", "在当前项目中 构建", "在 GitLab 打包", "在测试环境 构建", "在 /srv/app 构建", "在 workspace 目录 构建", "在项目仓库 打包", "在 main 构建机上操作"} {
		if got := requestedDraftHosts(s).build.names; len(got) != 0 {
			t.Errorf("unexpected build host inference for %q: %v", s, got)
		}
	}
	for _, s := range []string{"用 Git 检出", "在当前项目中 检出", "使用仓库 main 分支", "在工作目录 检出", "在 dev 分支 检出", "在 GitLab 使用 main 分支"} {
		if got := requestedDraftHosts(s).build.names; len(got) != 0 {
			t.Errorf("unexpected host inference for %q: %v", s, got)
		}
	}
}

func TestAgentGraphDestinationPaths(t *testing.T) {
	for prompt, want := range map[string]string{
		"仅部署，在 qa worker-b 部署到用户目录的测试站点。":                                "qa worker-b",
		"在 qa worker-b 上部署到用户主目录下的测试站点。":                                 "qa worker-b",
		"在 qa worker-b 部署到 ~/site。":                                      "qa worker-b",
		"在 qa worker-b 部署到用户主目录。不要在部署后添加独立后置检查。":                         "qa worker-b",
		"在 qa worker-b 部署到用户主目录。不要在部署后添加独立后置检查，禁止在 qa worker-b 部署到用户目录。": "",
		"在 qa worker-b 与 qa worker-c 两台机器分别部署到 /srv/site。":               "qa worker-b|qa worker-c",
		"分别部署到 A、B": "A|B",
		"别部署到 A、B":  "",
		"分别在 A、B 将上游 web-dist 目录部署到用户目录。": "A|B",
		"部署到 A、B":                            "A|B",
		"部署到用户目录的测试站点。":                      "",
		"部署到主目录下的站点。":                        "",
		"在当前项目中部署到用户目录。":                     "",
		"运行时选择服务器，在 qa worker-b 部署到 ~/site。": "",
		"禁止在 qa worker-b 部署到 ~/site。":        "",
	} {
		got := requestedDraftHosts(prompt)
		if strings.Join(got.deploy.names, "|") != want || len(got.build.names) > 0 {
			t.Errorf("%s: targets %+v", prompt, got)
		}
	}
}
