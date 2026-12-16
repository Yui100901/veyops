package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/gitmetadata"
)

func TestAgentGraphIntentFeedback(t *testing.T) {
	hook := object{"kind": "WEBHOOK"}
	poll := object{"kind": "CRON", "cronMode": "POLL"}
	timer := object{"kind": "CRON", "cronMode": "RUN"}
	for _, tc := range []struct {
		text    string
		rules   []any
		missing string
	}{
		{"保留原有 Webhook。只起草，不推送，不要声称已配置触发器", nil, "WEBHOOK"},
		{"迁移原 SCM 轮询和 Webhook", []any{hook}, "POLL"},
		{"迁移原 SCM 轮询和 Webhook", []any{poll}, "WEBHOOK"},
		{"迁移原 SCM 轮询和 Webhook", []any{hook, poll}, ""},
		{"每晚定时构建", []any{poll}, "RUN"},
		{"每晚定时构建", []any{timer}, ""},
		{"定时检查主分支，有变更就构建", []any{timer}, "POLL"},
		{"别创建 Webhook，只做本地构建", nil, ""},
		{"不需要任何自动触发，请保留手动发布", nil, ""},
		{"将结果发送到通知 Webhook", nil, ""},
		{"不要为我配置轮询", nil, ""},
		{"检查仓库状态，不推送", nil, ""},
		{"手动执行，禁止推送", nil, ""},
	} {
		got := draftScheduleCues(tc.text).missing(tc.rules, true)
		if (got == "") != (tc.missing == "") || !strings.Contains(got, tc.missing) {
			t.Errorf("%q: %q", tc.text, got)
		}
	}
	if !draftScheduleCues("Git 标签发布").tagOnly || draftScheduleCues("添加 Docker 镜像标签").tagOnly || !draftScheduleCues("仅手动部署").manual {
		t.Fatal("manual and tag-specific workflows must not gain branch rules")
	}
	if draftScheduleCues("仓库推送时打包").missing(nil, false) != "" {
		t.Fatal("suggested a source trigger without a repository")
	}
	for _, tc := range []struct {
		text   string
		args   object
		assets draftArtifacts
	}{
		{"并行构建两个应用", object{}, draftArtifacts{}},
		{"生成 3 份产物", object{}, draftArtifacts{outputs: []object{{}}}},
		{"只打包", object{"deployCommand": "deploy"}, draftArtifacts{}},
		{"上游构建成功后部署", object{"repositoryId": "repo"}, draftArtifacts{}},
		{"A 构建成功后分发到 B 和 C，复用已有产物", object{"downstream": []any{object{}}}, draftArtifacts{}},
		{"为应用生成必要资源，通过 Helm 部署", object{"deployCommand": "helm upgrade"}, draftArtifacts{}},
	} {
		if checkDraftIntent(tc.text, tc.args, tc.assets) == nil {
			t.Errorf("missing correction: %s", tc.text)
		}
	}
	for _, text := range []string{"Helm 部署，不新建服务", "Docker Compose 部署必要资源，不要创建服务", "请生成必要资源，传输文件"} {
		if checkDraftIntent(text, object{"deployCommand": "release"}, draftArtifacts{}) != nil {
			t.Error("assumed service creation", text)
		}
	}
	if checkDraftIntent("无需并行构建，最多生成三份产物", object{}, draftArtifacts{}) != nil {
		t.Error("mismatched negative instruction")
	}
}

func TestAgentGraphHistoryInputReview(t *testing.T) {
	for _, text := range []string{
		"回滚到历史版本", "发布历史版本", "历史制品部署，仅手动", "把历史站点版本部署到预发",
		"仅部署，选同一次历史构建的镜像和部署清单。禁止重新构建。不要生成额外探针。",
		"使用历史产物发布到测试环境，先生成执行链，不发布",
	} {
		if !requiresHistoryInput(text) {
			t.Errorf("missing required selector: %s", text)
		}
	}
	for _, text := range []string{
		"不使用历史版本部署", "仅查询历史部署记录", "查询历史构建日志后部署", "从历史归档重新构建后部署",
		"按 Git 历史版本部署", "上游构建成功后部署，保留历史版本", "本次构建或历史版本二选一部署",
		"分别生成两条执行链，第一条构建，第二条用历史产物回滚", "历史版本不要部署", "只构建", "部署后保留历史制品",
	} {
		if requiresHistoryInput(text) {
			t.Errorf("unexpected required selector: %s", text)
		}
	}
	for source, want := range map[string]bool{"FIXED": true, "RUN_PARAMETER": true, "CURRENT": false, "UPSTREAM": false} {
		a := draftArtifacts{inputs: []object{{"source": "CURRENT"}, {"source": source}}}
		if a.hasHistoryInput() != want {
			t.Errorf("wrong eligibility for %s", source)
		}
	}
}

func TestAgentGraphManifestHints(t *testing.T) {
	hints := manifestBuildHints([]gitmetadata.BuildFile{{Kind: "Gradle", Path: "untrusted.gradle"}, {Kind: "Gradle"}, {Kind: "other"}, {Kind: "CMake"}})
	if len(hints) != 2 || !strings.Contains(hints[0], "Gradle") || strings.Contains(strings.Join(hints, ""), "untrusted") {
		t.Fatal(hints)
	}
	for _, text := range []string{"只分析构建工具", "从 Jenkins 迁移部署", "用历史版本部署"} {
		if (&chatTurn{text: text}).needsBuildHints() {
			t.Errorf("unexpected build advice: %s", text)
		}
	}
	if !(&chatTurn{text: "创建执行流"}).needsBuildHints() {
		t.Error("missing context")
	}
}

func TestAgentDraftNamedBranch(t *testing.T) {
	for text, want := range map[string]string{
		"检出 dev 分支，不要生成示例脚本。":                      "dev",
		"分支为 dev。无需输出示例代码。":                        "dev",
		"dev 分支仅作示例。":                              "",
		"在 qa worker-a 上检出 dev 分支，只构建，不部署。不要生成探针。": "dev",
		"请用 Git 分支为 dev，只生成草稿。不要发布。":               "dev",
		"使用分支：refs/heads/feat/foo。不要生成探针。":         "feat/foo",
		"dev 分支 Webhook，不要执行。":                     "dev",
		"dev、test 分支需分别构建":                         "",
		"分支为 main 或 dev":                           "",
		"请不要发布，检出 release/v3 分支":                   "release/v3",
		"不要发布。分支为 dev，只做构建。":                       "dev",
		"不要检出 stable 分支，只分析":                       "",
		"例如，检出 stable 分支。":                         "",
		"禁止使用分支为 dev 的仓库":                          "",
		"分支为 main，切换到 dev 分支":                      "",
		"轮询 poll-demo 分支，发现变更就构建":                  "poll-demo",
		"请监听refs/heads/release/1.2分支":              "release/1.2",
		"不要监听 test 分支":                             "",
		"dev 分支和 test 分支要分开":                       "",
		"Git 分支构建":                                 "",
		"检查 dev 分支后轮询 dev 分支":                      "dev",
	} {
		if got := draftNamedBranch(text); got != want {
			t.Errorf("%q got %q, want %q", text, got, want)
		}
	}
}

func TestAgentReviewDoesNotInventTriggers(t *testing.T) {
	for _, text := range []string{"发布服务，手动确认。按要求配置触发规则，禁止推送", "部署前人工审批", "手动触发即可", "不要添加触发器"} {
		if !draftScheduleCues(text).manual {
			t.Errorf("unexpected automatic trigger for %s", text)
		}
	}
	for _, text := range []string{"main 推送触发构建，部署前手动确认", "定时构建后人工确认", "上游成功后人工审批", "Webhook 推送时先手动确认", "API 触发并人工确认"} {
		c := draftScheduleCues(text)
		if c.manual || c.reviewNote() == "" {
			t.Errorf("lost explicit trigger or review caveat for %s", text)
		}
	}
	if draftScheduleCues("Git 标签推送，人工确认").manual || draftScheduleCues("手动运行").reviewNote() != "" {
		t.Error("confused the trigger type with manual approval")
	}
}

func TestAgentBriefProjectGuidance(t *testing.T) {
	for _, test := range []struct{ text, cue string }{
		{"打包发布，缺少签名密钥则停止", `test -n "$KEYSTORE_PASSWORD"`},
		{"双仓构建", "go build"},
		{"用 Puma 部署 Rails", "assets:precompile"},
		{"Laravel 发布执行链", "php artisan"},
		{"构建 Rust 二进制归档", "target/release"},
		{"CMake 构建安装目录", "cmake --install"},
		{"整套服务回滚", "serviceIds"},
	} {
		guide := (&chatTurn{text: test.text}).draftingGuidance()
		if !strings.Contains(guide, test.cue) || strings.Contains((&chatTurn{text: "起草单仓执行链"}).draftingGuidance(), test.cue) {
			t.Errorf("unexpected guidance for %q", test.text)
		}
	}
	// Keep sensitive arguments out of receipts. The suggested presence
	// check should pass without relaxing the rejection of assignments.
	for command, sensitive := range map[string]bool{
		`test -n "$KEYSTORE_PASSWORD" || exit 1`: false,
		`KEYSTORE_PASSWORD=fixture`:              true,
	} {
		args := encode(object{"buildCommand": command})
		if sensitiveToolArguments(args) != sensitive {
			t.Errorf("unexpected argument classification for %q", command)
		}
	}
}

func TestAgentHistoryDraftGuide(t *testing.T) {
	for text, want := range map[string]bool{
		"无须重建，选择同一次历史构建的产物部署":     true,
		"使用相同构建批次的历史版本回滚，不需要其他服务": true,
		"历史版本不限定来自同一批次":           false,
		"同一批服务器":     false,
		"生成历史产物部署流程": false,
	} {
		if sameHistoryRun(text) != want {
			t.Fatalf("unintended build restriction: %s", text)
		}
	}
	for text, want := range map[string]bool{"起草调用历史版本的执行链": true, "构建并发布": false, "查询日志": false} {
		if strings.Contains((&chatTurn{text: text}).draftingGuidance(), "newArtifacts") != want {
			t.Errorf("history guidance %s", text)
		}
	}
}

func TestAgentMigrationToolReview(t *testing.T) {
	for text, want := range map[string]string{
		"迁移这条执行链，Scala，`builder-cli` 外部工具，手动": "builder-cli",
		"迁移原任务，依赖外部 build.v2 工具，不实际运行":        "build.v2",
		"迁移项目，保留外部工具 Pack-1":                  "Pack-1",
		"迁移执行链，外部工具 nameA 和外部工具 nameB":        "",
		"迁移执行链，外部工具未指定":                       "",
		"迁移项目，保留外部工具 runner，只检查依赖":            "",
		"迁移时不要调用外部工具 pack":                    "",
		"安装外部工具 builder":                      "",
	} {
		if have := migrationTool(text); have != want {
			t.Errorf("%s got %q, want %q", text, have, want)
		}
	}
	for _, script := range []string{"command -v build.v2 || exit 1", "# build.v2 test", "build.v2 --version", "echo build.v2", "buildXv2 test", "build.v22 test", "if ! command -v build.v2; then exit 1; fi"} {
		if reviewToolCall("build.v2", []object{{"shell": object{"command": script}}}) == "" {
			t.Errorf("mistook probe for invocation: %s", script)
		}
	}
	for _, script := range []string{"set -eu\nbuild.v2 \"$OUTPUT\"", "command -v build.v2 && build.v2 test", "exec ./build.v2", "  /opt/bin/build.v2 --test", "build.v2 -V\nbuild.v2 \"$@\""} {
		if got := reviewToolCall("build.v2", []object{{"build": object{"buildCommand": script}}}); got != "" {
			t.Errorf("missed invocation: %s", script)
		}
	}
	turn := chatTurn{text: "把工作迁移成执行链，原任务依赖外部 ToolX 工具，Dockerfile 使用 Nginx"}
	if hint := turn.draftingGuidance(); !strings.Contains(hint, "待填原工具参数") || strings.Contains(hint, "ToolX") || strings.Contains(hint, "nginx -t") {
		t.Fatal("prioritize the declared tool without interpolating user text")
	}
	turn.text += "。原任务有 docker run。"
	if !strings.Contains(turn.draftingGuidance(), "端口映射") {
		t.Fatal("dropped explicit deployment guidance")
	}
}

func TestAgentGraphTagScope(t *testing.T) {
	for _, negative := range []string{"Docker 镜像标签发布", "仅手动触发，按 Git 标签检出", "用 Git 标签检出，不要触发", "不要监听 Git 标签推送", "查询 Git 标签", "不使用 Git 标签触发"} {
		if draftScheduleCues(negative).tagEvent {
			t.Errorf("unexpected tag trigger for %s", negative)
		}
	}
	for text, want := range map[string]string{
		"Git 标签推送时构建":                "",
		"仅允许语义化版本标签推送":               "SEMVER",
		"Git 标签触发，只接受 v 开头的 Git 标签。": "v*",
		"Git 标签触发，只在 release 系列标签生成": "release*",
		"Git 标签触发，仅接受Prod/v开头的标签":    "Prod/v*",
	} {
		if !draftScheduleCues(text).tagEvent || requestedTagPattern(text) != want {
			t.Errorf("did not preserve requested filter for %s", text)
		}
	}
}

func TestAgentGraphPollOnChange(t *testing.T) {
	const prompt = "在 qa worker-b 每分钟按 Asia/Shanghai 轮询测试仓库 stable 分支，首次记录基线，不变不构建。变更时检出并生成文件。请处理轮询触发器。不要生成示例脚本。"
	if got := requestedDraftHosts(prompt).build.names; len(got) != 1 || got[0] != "qa worker-b" {
		t.Fatalf("lost polling host: %v", got)
	}
	checks := map[string]draftCriterion{}
	for _, c := range draftTextCriteria(prompt) {
		checks[c.Kind] = c
	}
	if checks["BRANCH"].Match != "stable" || checks["POLL"].Match != "POLL" || checks["NO_BUILD"].Kind != "" {
		t.Fatalf("wrong criteria: %+v", checks)
	}
	source := object{"repositoryId": "repo", "ref": object{"kind": "BRANCH", "value": "stable"}}
	start := object{"id": "build", "start": object{"sources": []any{source}}}
	rule := object{"flowId": "build", "kind": "CRON", "cronMode": "POLL", "repositoryId": "repo", "ref": "refs/heads/stable"}
	review := draftReview{starts: []object{start}, rules: []object{rule}}
	for _, kind := range []string{"BRANCH", "POLL"} {
		if review.check(checks[kind]).Status != "SATISFIED" {
			t.Errorf("valid %s rejected", kind)
		}
	}
	rule["ref"] = "refs/heads/main"
	if review.check(checks["BRANCH"]).Status != "MISSING" {
		t.Error("polling the wrong branch")
	}
	rule["kind"] = "WEBHOOK"
	if review.check(checks["BRANCH"]).Status != "MISSING" {
		t.Error("webhook for the wrong branch")
	}
	rule["kind"] = "CRON"
	rule["cronMode"] = "RUN"
	if review.check(checks["POLL"]).Status != "MISSING" {
		t.Error("a timer cannot replace polling")
	}
	rule["ref"] = "refs/heads/stable"
	source["ref"] = object{"kind": "BRANCH", "value": "dev"}
	if review.check(checks["BRANCH"]).Status != "MISSING" {
		t.Error("checking out the wrong branch")
	}
	turn := chatTurn{text: prompt}
	if _, _, err := turn.triggerEvidence("repo", "main", nil, true); err == nil {
		t.Error("trigger evidence accepted a different branch")
	}
	for _, negative := range []string{"不轮询项目仓库", "无需设置轮询仓库", "不要轮询测试仓库 stable 分支", "仅手动，禁止轮询", "定时检查服务健康状态"} {
		if draftScheduleCues(negative).poll {
			t.Errorf("unexpected poll for %s", negative)
		}
	}
}

func TestAgentGraphConditionalSkip(t *testing.T) {
	for prompt, want := range map[string]bool{
		"轮询仓库，无变化，不构建。变更时构建。":      false,
		"轮询仓库，没变时, 不重新构建。":         false,
		"轮询仓库，无变化，不构建。禁止在目标机重新构建。": true,
		"轮询仓库，无变化不重新构建":            false,
		"轮询仓库，未变更时不构建":             false,
		"轮询仓库，未发生变化就不打包":           false,
		"无变化不构建，发布到 B 时禁止在目标机重新构建": true,
		"仅部署，请不要构建":                true,
	} {
		found := false
		for _, c := range draftTextCriteria(prompt) {
			found = found || c.Kind == "NO_BUILD"
		}
		if found != want {
			t.Errorf("NO_BUILD for %s was %t, want %t", prompt, found, want)
		}
	}
}
