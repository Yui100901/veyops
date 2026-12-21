package control

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAgentGraphExplicitCriteria(t *testing.T) {
	text := "只在构建机 A 构建，成功后把镜像部署到 B、C，不能在目标机重新构建。"
	targets := requestedDraftHosts(text)
	if !slices.Equal(targets.build.names, []string{"构建机 A"}) || !slices.Equal(targets.deploy.names, []string{"B", "C"}) {
		t.Fatalf("wrong role assignment: %+v", targets)
	}
	if changed := requestedDraftHosts("在 B 上构建，成功后部署到 C、A"); !slices.Equal(changed.build.names, []string{"B"}) || !slices.Equal(changed.deploy.names, []string{"C", "A"}) {
		t.Fatal(changed)
	}
	for prompt, expected := range map[string][]string{
		text:             {"UPSTREAM_SUCCESS", "NO_BUILD", "UPSTREAM_IMAGE"},
		"只构建，不部署":        {"BUILD", "NO_DEPLOY"},
		"把站点发布到测试环境":     {"ENVIRONMENT"},
		"构建成功后部署":        {"BUILD_BEFORE_DEPLOY"},
		"镜像标签示例为 latest": {},
		"仅手动回滚，使用同一次构建的一份 Compose 清单和两个镜像": {"MANUAL", "HISTORY", "SAME_RUN", "ARTIFACT_KIND", "ARTIFACT_KIND"},
		"只接受 release-* 标签推送触发":             {"TAG"},
		"前后端并行构建后汇合，检查通过后部署":               {"PARALLEL_JOIN", "CHECK_BEFORE_DEPLOY"},
	} {
		var kinds []string
		for _, c := range draftTextCriteria(prompt) {
			kinds = append(kinds, c.Kind)
		}
		if !slices.Equal(kinds, expected) {
			t.Errorf("%s: %v", prompt, kinds)
		}
	}
	if requestedTagPattern("只接受 release-* 标签推送触发") != "release-*" {
		t.Fatal("lost literal scope")
	}
	if !draftAnalysisOnly.MatchString("仅分析，不要创建") || draftAnalysisOnly.MatchString("请起草，不要创建服务") {
		t.Fatal("analysis-only boundary")
	}
}

func TestAgentGraphLocalCorrection(t *testing.T) {
	turn := chatTurn{history: []object{
		{"role": "USER", "content": "生成三个产物"},
		{"role": "USER", "content": "请在 build-01 上构建 main 分支，只构建，保留 Webhook，TOKEN=private-secret"},
		{"role": "ASSISTANT", "content": "加入并行构建和三个镜像"},
	}, text: "改成手动，其他不变"}
	criteria, err := turn.collectDraftCriteria(nil, "", nil, requestedDraftHosts(turn.draftInstructions()[0]))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, c := range criteria {
		kinds = append(kinds, c.Kind)
	}
	if !slices.Equal(kinds, []string{"BUILD", "NO_DEPLOY", "BRANCH", "MANUAL", "SERVERS"}) || strings.Contains(encode(criteria), "private-secret") {
		t.Fatal(criteria)
	}
}

func TestAgentGraphResourceCriteria(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		project, repo, service := uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", project)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'site','https://example.test/site.git',1,1)", repo, project)
		f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'站点','my-site',1,1)", service, project)
		turn := chatTurn{project: project, text: "请检出仓库 site，绑定服务「站点」，使用变量集「测试」"}
		criteria, err := turn.collectDraftCriteria(f.q, project, nil, draftHostRequest{})
		if err != nil || len(criteria) != 3 || !slices.Equal(criteria[0].IDs, []string{repo}) || !slices.Equal(criteria[1].IDs, []string{service}) || len(criteria[2].IDs) != 0 {
			t.Fatal(criteria, err)
		}
		scopes := map[string]proposalScope{project: {conversationScope: conversationScope{RepositoryIDs: []string{}}}}
		criteria, err = turn.collectDraftCriteria(f.q, project, scopes, draftHostRequest{})
		if err != nil || len(criteria[0].IDs) != 0 || strings.Contains(encode(criteria), repo) {
			t.Fatal("hidden repo", err)
		}
		turn.text = "仅分析，不要生成草稿"
		if proposal, err := turn.graphSuggestion(f.q, object{"name": "bad", "projectId": project, "buildCommand": "make"}, nil); err == nil || proposal != nil {
			t.Fatal("ignored analysis-only request")
		}
	})
}

// Retain a visible producer ID only after an exact, unambiguous match in
// the current draft. An artifact slug is not a second upstream entry.
func TestAgentDraftNamedSuccess(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := newRuleFixture(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		turn := chatTurn{project: f.project}
		for _, text := range []string{
			"独立的仅部署链，由 start 成功触发并引用它产出的 site 镜像，不要重新检出构建。",
			"start 成功时触发，使用上游 site-dist 目录。",
			"由「start」成功触发并引用它产出的 site 镜像。",
			"由“start”成功时触发，使用上游 site-dist 目录。",
			"仅消费同一次 start 上游生成的目录，不检出。上游成功时自动触发。",
		} {
			named, err := turn.namedDraftCriteria(f.q, f.project, text, nil)
			if err != nil || len(named) != 1 || named[0].Kind != "PRODUCER" || !slices.Equal(named[0].IDs, []string{"start"}) {
				t.Errorf("%s: wrong producer: %+v, %v", text, named, err)
				continue
			}
			cs := draftTextCriteria(text)
			ix := slices.IndexFunc(cs, func(c draftCriterion) bool { return c.Kind == "UPSTREAM_SUCCESS" })
			if ix < 0 {
				t.Errorf("missing dependency in %q: %v", text, cs)
				continue
			}
			input := object{"source": "UPSTREAM", "artifactDefinitionId": "site"}
			rule := object{"kind": "UPSTREAM", "flowId": "deploy", "upstreamFlowId": "start", "upstreamStatus": "SUCCESS"}
			review := newDraftReview(object{"nodes": []any{object{"id": "deploy", "type": "START", "start": object{"artifacts": []any{input}}}}, "endpoints": []any{object{"startId": "deploy"}}}, []object{rule}, nil, nil, nil)
			if review.check(named[0]).Status != "SATISFIED" || review.check(cs[ix]).Status != "SATISFIED" {
				t.Error("valid upstream rejected")
			}
			for key, wrong := range map[string]string{"flowId": "elsewhere", "upstreamFlowId": "second", "upstreamStatus": "FAILED"} {
				original := rule[key]
				rule[key] = wrong
				if review.check(named[0]).Status != "MISSING" {
					t.Errorf("accepted wrong %s", key)
				}
				rule[key] = original
			}
			input["source"] = "RUN_PARAMETER"
			if review.check(cs[ix]).Status != "MISSING" {
				t.Error("accepted manual version")
			}
			review.rules = nil
			input["source"] = "UPSTREAM"
			if review.check(cs[ix]).Status != "MISSING" {
				t.Error("accepted missing trigger")
			}
		}
		for _, text := range []string{"使用上游 site-dist 目录", "复用上游 web/app 镜像", "不要由 start 成功触发并部署", "不要由「start」成功触发并使用其镜像", "上游 start 成功后触发通知", "构建成功后发送通知", "打包成功后触发通知"} {
			if cs, err := turn.namedDraftCriteria(f.q, f.project, text, nil); err != nil || len(cs) != 0 {
				t.Errorf("%s: false producer %v %v", text, cs, err)
			}
		}
		hidden := map[string]proposalScope{f.project: {conversationScope: conversationScope{DeniedActions: []string{"list_execution_flows"}}}}
		checkPending := func(text string, scope map[string]proposalScope) {
			t.Helper()
			cs, err := turn.namedDraftCriteria(f.q, f.project, text, scope)
			if err != nil || len(cs) != 1 || cs[0].Kind != "PRODUCER" || len(cs[0].IDs) != 0 || cs[0].Context != "" {
				t.Errorf("%s: wrong evidence %v %v", text, cs, err)
			}
		}
		checkPending("由 start 成功触发并引用上游产物", hidden)
		checkPending("由「start」成功触发并引用上游产物", hidden)
		checkPending("由 missing 成功触发并引用上游产物", nil)
		checkPending("由 Build 成功触发并引用上游产物", nil)
		f.def["flows"] = items(f.def["flows"])[1:]
		f.put(t, "update execution_graphs set draft_json=? where project_id=?", encode(f.def), f.project)
		checkPending("由 start 成功触发并引用上游产物", nil)
		cs, err := turn.namedDraftCriteria(f.q, f.project, "由 Build 成功触发并引用上游产物", nil)
		if err != nil || len(cs) != 1 || !slices.Equal(cs[0].IDs, []string{"second"}) {
			t.Errorf("unique name %v %v", cs, err)
		}
	})
}

func TestAgentDraftReleaseApproval(t *testing.T) {
	review := newDraftReview(object{
		"nodes":     []any{object{"id": "start", "type": "START"}, object{"id": "review", "operation": "SOURCE_REVIEW"}, object{"id": "test", "operation": "CHECK"}, object{"id": "write", "operation": "SHELL", "shell": object{"command": "echo 等待人工审批"}}},
		"endpoints": []any{object{"startId": "start"}},
	}, nil, nil, nil, []string{"write"})
	for _, text := range []string{"人工审批后再替换 JAR", "审批后切换版本", "部署前需要等待审批", "切流前需要批准", "先部署，等待人工审批，通过后切流", "main 推送触发构建，部署前手动确认", "上游成功 + 审批", "先执行检查，人工确认后再上线"} {
		cs := draftTextCriteria(text)
		found := false
		for _, c := range cs {
			if c.Kind == "RELEASE_APPROVAL" {
				found = true
				if check := review.check(c); check.Status != "MISSING" || !strings.Contains(check.Detail, "审批") {
					t.Errorf("false approval evidence %+v", check)
				}
			}
		}
		if !found {
			t.Errorf("lost approval for %q", text)
			continue
		}
		rec, _ := parseObject(encode(object{"definition": object{"requirements": review.inspect(cs)}}))
		if !strings.Contains(draftReviewSummary(rec), "审批") {
			t.Error("missing approval in summary")
		}
		if strings.Contains(text, "推送") && !slices.ContainsFunc(cs, func(c draftCriterion) bool { return c.Kind == "PUSH" }) {
			t.Error("lost webhook")
		}
	}
	for _, text := range []string{"仅手动启动", "手动确认启动", "源码审核", "检出后先人工确认源码", "无需审批后部署", "不需要人工审批", "取消部署前审批", "禁止自动部署，只构建", "不用手动审批，推送时构建"} {
		for _, c := range draftTextCriteria(text) {
			if c.Kind == "RELEASE_APPROVAL" {
				t.Errorf("invented approval for %q", text)
			}
		}
	}
}

func TestAgentDraftDeploymentFrequency(t *testing.T) {
	review := newDraftReview(object{"nodes": []any{object{"id": "start", "type": "START"}, object{"id": "build", "operation": "BUILD"}, object{"id": "deploy", "operation": "SHELL"}}, "endpoints": []any{object{"startId": "start"}}}, nil, nil, nil, []string{"deploy"})
	for _, tc := range []struct {
		text          string
		once, noBuild bool
	}{
		{"双仓并行构建，任一仓 main 推送后只部署一次。", true, false},
		{"请先构建，汇合后仅部署 1 次", true, false},
		{"禁止重新构建，推送后只部署一次", true, true},
		{"只部署历史版本，不检出", false, true},
		{"仅部署，使用选定产物", false, true},
		{"轮询源码，未变更时不构建", false, false},
	} {
		cs := draftTextCriteria(tc.text)
		got := func(kind string) bool {
			return slices.ContainsFunc(cs, func(c draftCriterion) bool { return c.Kind == kind })
		}
		if got("NO_BUILD") != tc.noBuild || got("DEPLOY_ONCE") != tc.once {
			t.Errorf("requirements for %q: %+v", tc.text, cs)
		}
		for _, c := range cs {
			if c.Kind == "DEPLOY_ONCE" {
				if check := review.check(c); check.Status != "PENDING" || !strings.Contains(check.Detail, "事件") {
					t.Errorf("unsupported proof of deduplication: %+v", check)
				}
			}
		}
	}
}

func TestAgentDraftKeepTriggerWithReleaseGate(t *testing.T) {
	for _, text := range []string{"人工审批后再替换 JAR", "部署前手动确认", "无需人工批准"} {
		cs := mergeDraftCriteria(draftTextCriteria("收到 Webhook 后构建"), draftTextCriteria(text))
		if !slices.ContainsFunc(cs, func(c draftCriterion) bool { return c.Kind == "PUSH" }) {
			t.Errorf("review replaced an earlier webhook in %q", text)
		}
	}
	for text, want := range map[string]string{
		"收到 Webhook 后构建，也支持手动运行，人工审批后部署。": "PUSH",
		"手动启动，部署前人工审批。":                   "MANUAL",
		"收到 Webhook 后构建，仅人工审批后再部署。":       "PUSH",
		"轮询仓库，只有变更才构建，只允许手动确认后再上线。":       "POLL",
		"由 start 成功时触发并使用其镜像，仅人工批准后再部署。":  "UPSTREAM_SUCCESS",
		"仅手动启动，部署前需要人工审批。":                "MANUAL",
	} {
		var kinds []string
		for _, c := range draftTextCriteria(text) {
			kinds = append(kinds, c.Kind)
		}
		if !slices.Contains(kinds, want) || !slices.Contains(kinds, "RELEASE_APPROVAL") || slices.Contains(kinds, "MANUAL") != (want == "MANUAL") {
			t.Errorf("%q: expected %s and release gate, got %v", text, want, kinds)
		}
	}
}

func TestAgentDraftIgnoreSuccessNotifications(t *testing.T) {
	for _, text := range []string{"上游 start 成功后触发通知", "打包成功后触发通知", "不要由上游 start 成功触发并使用其镜像", "不要由「start」成功触发并部署"} {
		for _, c := range draftTextCriteria(text) {
			if c.Kind == "UPSTREAM_SUCCESS" || c.Kind == "BUILD_BEFORE_DEPLOY" {
				t.Errorf("inferred %s for %q", c.Kind, text)
			}
		}
	}
}

func TestAgentStandaloneUpstreamSuccess(t *testing.T) {
	child := object{"id": "release"}
	review := draftReview{starts: []object{child}}
	rule := object{"kind": "UPSTREAM", "upstreamStatus": "SUCCESS", "upstreamFlowId": "build", "flowId": "release"}
	for _, prompt := range []string{
		"按要求配置触发器。Linux systemd，上游成功。仅起草，不发布。",
		"扇出到两个环境，上游成功并行。",
		"蓝绿发布，上游成功 + 审批。先部署待切换环境，再切流。",
		"触发方式为上游成功",
	} {
		criteria := draftTextCriteria(prompt)
		i := slices.IndexFunc(criteria, func(c draftCriterion) bool { return c.Kind == "UPSTREAM_SUCCESS" })
		if i < 0 {
			t.Errorf("lost upstream condition for %q", prompt)
			continue
		}
		c := criteria[i]
		review.rules = []object{rule}
		if review.check(c).Status != "SATISFIED" {
			t.Errorf("%q requires a trigger, not an artifact", prompt)
		}
		for _, rules := range [][]object{nil,
			{{"kind": "UPSTREAM", "upstreamStatus": "FAILED", "upstreamFlowId": "build", "flowId": "release"}},
			{{"kind": "UPSTREAM", "upstreamStatus": "SUCCESS", "upstreamFlowId": "release", "flowId": "release"}},
			{{"kind": "UPSTREAM", "upstreamStatus": "SUCCESS", "upstreamFlowId": "build", "flowId": "other"}},
		} {
			review.rules = rules
			if review.check(c).Status != "MISSING" {
				t.Errorf("%q accepted %+v", prompt, rules)
			}
		}
		fanout := draftReview{starts: []object{{"id": "build"}, child, {"id": "other"}}, rules: []object{rule}}
		if fanout.check(c).Status != "MISSING" {
			t.Error("missed an unbound child")
		}
	}
	review.rules = []object{rule}
	cs := draftTextCriteria("触发条件：上游成功。使用上游镜像部署。")
	if !slices.ContainsFunc(cs, func(c draftCriterion) bool {
		return c.Kind == "UPSTREAM_SUCCESS" && review.check(c).Status == "MISSING"
	}) {
		t.Error("an explicit upstream image still needs an artifact binding")
	}
	cs = draftTextCriteria("上游成功 + 审批。")
	if !slices.ContainsFunc(cs, func(c draftCriterion) bool { return c.Kind == "RELEASE_APPROVAL" }) {
		t.Error("lost the approval condition")
	}
	for _, prompt := range []string{"当前上游成功。", "上游成功后触发通知", "不要上游成功。", "不需要上游成功并行。", "仅手动启动，不要由上游成功触发。"} {
		for _, c := range draftTextCriteria(prompt) {
			if c.Kind == "UPSTREAM_SUCCESS" {
				t.Errorf("unexpected dependency for %q", prompt)
			}
		}
	}
}

func TestAgentPollingConditionalSkip(t *testing.T) {
	for _, text := range []string{"没有新提交，就不构建", "无更改，则不再构建", "无变化就不重新构建", "未变时, 则不打包", "没有变更时，就不检出"} {
		prompt := "每分钟轮询 stable 分支，" + text + "。变更时构建。"
		cs := draftTextCriteria(prompt)
		contains := func(k string) bool {
			return slices.ContainsFunc(cs, func(c draftCriterion) bool { return c.Kind == k })
		}
		if contains("NO_BUILD") || !contains("POLL") || !contains("BRANCH") {
			t.Errorf("wrong conditional skip for %s", text)
		}
		cs = draftTextCriteria(prompt + "禁止在目标机重新构建。")
		if !contains("NO_BUILD") {
			t.Error("lost the target restriction")
		}
	}
}

func TestAgentGraphConsumerArtifacts(t *testing.T) {
	const produce = "在 A 上构建站点镜像和目录，登记两项产物。构建成功后触发下游，"
	for _, tc := range []struct {
		text  string
		image bool
	}{
		{produce + "只将上游 web-dist 目录部署到 B、C。", false},
		{produce + "使用上游配置文件，不需要重新构建。", false},
		{produce + "消费上游目录和镜像。", true},
		{produce + "使用同一份上游镜像，部署到用户目录。", true},
		{"在 A 上构建站点镜像，构建成功后分发到 B、C。", true},
		{"由「build」成功触发并引用它产出的 site 镜像。", true},
	} {
		var image, success bool
		for _, c := range draftTextCriteria(tc.text) {
			if c.Kind == "UPSTREAM_IMAGE" {
				image = true
			}
			if c.Kind == "UPSTREAM_SUCCESS" && c.Match == "UPSTREAM" {
				success = true
			}
		}
		if !success || image != tc.image {
			t.Errorf("lost or invented dependency for %s: success=%v image=%v", tc.text, success, image)
		}
	}
}

// A successful build on a separate producer does not imply another build on
// each deployment target. Inspect the edge and its inputs independently.
func TestAgentConsumerBuildScope(t *testing.T) {
	const consumer = "A 构建成功后把镜像自动部署到 B 和 C。"
	checks := draftTextCriteria(consumer)
	find := func(kind string) draftCriterion {
		t.Helper()
		for _, c := range checks {
			if c.Kind == kind {
				return c
			}
		}
		t.Fatalf("missing %s in %+v", kind, checks)
		return draftCriterion{}
	}
	if slices.ContainsFunc(checks, func(c draftCriterion) bool { return c.Kind == "BUILD_BEFORE_DEPLOY" }) {
		t.Fatalf("forced a local rebuild: %+v", checks)
	}
	upstream, image := find("UPSTREAM_SUCCESS"), find("UPSTREAM_IMAGE")
	input := object{"artifactDefinitionId": "site", "source": "UPSTREAM"}
	rule := object{"flowId": "deploy", "kind": "UPSTREAM", "upstreamFlowId": "builder", "upstreamStatus": "SUCCESS"}
	r := draftReview{
		starts:      []object{{"id": "deploy", "start": object{"artifacts": []any{input}}}},
		definitions: map[string]object{"site": {"kind": "DOCKER_IMAGE"}},
		rules:       []object{rule},
	}
	if upstream.Match != "UPSTREAM" || r.check(upstream).Status != "SATISFIED" || r.check(image).Status != "SATISFIED" {
		t.Fatal("lost a real input or its success dependency")
	}
	for _, status := range []string{"FAILED", ""} {
		rule["upstreamStatus"] = status
		if r.check(upstream).Status != "MISSING" {
			t.Fatalf("accepted %q", status)
		}
	}
	rule["upstreamStatus"] = "SUCCESS"
	input["source"] = "RUN_PARAMETER"
	if r.check(upstream).Status != "MISSING" {
		t.Fatal("runtime selection was treated as upstream evidence")
	}
	input["source"] = "UPSTREAM"
	r.rules = nil
	if r.check(upstream).Status != "MISSING" {
		t.Fatal("accepted an unbound upstream")
	}
	for _, text := range []string{"构建成功后部署", "构建成功后将镜像自动部署到本机", "构建成功后把目录自动部署到 ~/site", "在同一入口先构建成功后把镜像自动部署到 B 和 C"} {
		cs := draftTextCriteria(text)
		if !slices.ContainsFunc(cs, func(c draftCriterion) bool { return c.Kind == "BUILD_BEFORE_DEPLOY" }) {
			t.Errorf("lost local build in %q: %+v", text, cs)
		}
	}
}

func TestAgentUpstreamParallelScope(t *testing.T) {
	const text = "上游并行构建成功就用产物部署整套 Compose 服务。"
	var g agentFlow
	start := g.add("START", "consumer")
	start["start"] = object{"artifacts": []any{object{"artifactDefinitionId": "web", "source": "UPSTREAM"}}}
	deploy := g.add("SHELL", "ship")
	g.add("END", "finish")
	canvas, err := g.canvas()
	if err != nil {
		t.Fatal(err)
	}
	rule := object{"flowId": start["id"], "kind": "UPSTREAM", "upstreamFlowId": "builder", "upstreamStatus": "SUCCESS"}
	r := newDraftReview(canvas, []object{rule}, nil, nil, []string{field(deploy, "id")})
	for _, tc := range []struct {
		text string
		want []string
	}{
		{text, []string{"上游入口=PENDING"}},
		{"上游构建成功后，先并行执行两项检查，汇合后再部署", []string{"主入口=MISSING"}},
		{text + "本入口也要并行执行检查，汇合后再部署。", []string{"上游入口=PENDING", "主入口=MISSING"}},
		{"前后端并行构建后汇合，再部署", []string{"主入口=MISSING"}},
		{"新建上游并行构建入口并汇合，成功后触发下游部署", []string{"主入口=MISSING"}},
	} {
		var got []string
		for _, c := range draftTextCriteria(tc.text) {
			if c.Kind == "PARALLEL_JOIN" {
				got = append(got, c.Scope+"="+r.check(c).Status)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q: %v, want %v", tc.text, got, tc.want)
		}
	}
}
