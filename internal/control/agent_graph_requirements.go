package control

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Never store copied prompts, variable values, repository contents or model
// guesses as acceptance criteria. Only user clauses can add a constraint.
// IDs are resolved separately against the authorized project projection.
type draftCriterion struct {
	Kind    string   `json:"kind"`
	Scope   string   `json:"scope"`
	Label   string   `json:"label"`
	Match   string   `json:"match,omitempty"`
	Commit  string   `json:"commit,omitempty"`
	Count   int      `json:"count,omitempty"`
	IDs     []string `json:"ids,omitempty"`
	Context string   `json:"context,omitempty"`
	Shared  bool     `json:"shared,omitempty"`
}

var (
	draftAnalysisOnly     = regexp.MustCompile(`(?:仅|只)(?:需|要|做)?(?:分析|评估|解释|查询|查看|给建议|讨论)|(?:禁止|不要|别|不需要|不允许|无需|不用)(?:为我|实际|直接)?(?:创建|生成|起草|新建)(?:任何|新的?)?(?:草稿|执行链|执行图|执行流|流水线|[，,。；;\s]|$)`)
	draftFollowup         = regexp.MustCompile(`(?:改成|改为|换成|只改|仅改|保留其|其他不变|其余不变|在此基础上|上一份|上一次|上个草稿|补充|修正|修复缺项|补齐缺项|沿用|继续修改)`)
	draftEnvironment      = regexp.MustCompile(`(?:部署|发布|上线|分发)到\s*(测试|生产|预发|开发|验收)环境`)
	draftOnlyBuild        = regexp.MustCompile(`(?:只|仅)(?:构建|编译|打包)|(?:不|无需|不用|禁止|不能|不要)(?:再|自动)?部署`)
	draftUnchangedSkip    = regexp.MustCompile(`(?:不变|未变|没变|(?:无|未|没有)(?:发生)?(?:变化|变更|改动|更改|新提交))时?\s*(?:[，,]\s*)?(?:则|就)?\s*(?:不再|不|无需|不用)(?:重新)?(?:构建|编译|打包|重建|检出)`)
	draftSingleDeploy     = regexp.MustCompile(`(?:只|仅)(?:需|可)?部署\s*(?:一|1)\s*次`)
	draftNoRebuild        = regexp.MustCompile(`(?:只|仅)部署|(?:禁止|不能|不要|不得|无需|不允许|不再|不)(?:在.{1,10})?(?:重新|再)?(?:构建|编译|打包|重建|检出)`)
	draftUpstreamParallel = regexp.MustCompile(`上游(?:的|入口)?\s*(?:并行|并发)(?:构建|打包|编译)(?:全部)?成功`)
	draftPositiveParallel = regexp.MustCompile(`(?:并行|并发)(?:执行|构建|打包|编译|跑|检查)|并行.{0,18}汇合`)
	draftNegativeParallel = regexp.MustCompile(`(?:禁止|不需要|不能|不要|不允许|无需|不)(?:再)?并[行发]`)
	// A trigger can be a standalone item in a list, without a deployment
	// verb. Anchor it to the whole clause so a status or notice cannot match.
	draftSuccessItem      = regexp.MustCompile(`(?:^|[，,。；;：:\n】])\s*(?:触发(?:方式|条件|器|策略)?(?:为|是)?\s*)?上游成功(?:[后时]?并行(?:执行)?|\s*[+＋]\s*(?:人工)?审批)?\s*(?:$|[。；;\n])`)
	draftUpstreamInput    = regexp.MustCompile(`(?:使用|消费|引用|复用|接收|分发)\s*(?:同一(?:次|份)?\s*)?上游|上游(?:的|所)?(?:产物|制品|镜像|目录|清单|文件|产出)`)
	draftAfterSuccess     = regexp.MustCompile(`(?:上游|构建|编译|打包)[^。；;\n]{0,32}?成功[^。；;\n]{0,30}?(?:部署|分发|发布|触发|下游)`)
	draftSuccessTrigger   = regexp.MustCompile(`(?:^|[，。；,;：:】\n]|由|上游(?:入口|执行链)?)\s*([a-zA-Z0-9][a-zA-Z0-9_.\-/]{0,99}|「[^「」\n]{1,100}」|“[^“”\n]{1,100}”|"[^"\n]{1,100}"|\x60[^\x60\n]{1,100}\x60)\s*成功(?:后|时)?(?:自动)?触发`)
	draftConsumedProducer = regexp.MustCompile(`(?:消费|使用|引用|同一次|来自)\s*([a-zA-Z0-9][a-zA-Z0-9_.\-/]{0,99})\s*上游(?:产出|生成)`)
	draftProducerNegative = regexp.MustCompile(`(?:不要|无需|禁止|不用|不能|不允许|不再|不|别)(?:再|使用|绑定|指定|在|由)?\s*$`)
	draftSuccessNotice    = regexp.MustCompile(`^\s*成功(?:后|时)?(?:自动)?(?:触发|发送)通知`)
	draftProducerArtifact = regexp.MustCompile(`(?i)^\s*(?:的\s*)?(?:Docker\s*)?(?:目录|镜像|清单|文件|产物|制品|归档)`)
	draftConsumerIntent   = regexp.MustCompile(`(?:引用|消费|产出|产物|制品|镜像|目录|清单|文件|分发)`)
	draftManifest         = regexp.MustCompile(`(?i)(?:compose\s*|部署)清单`)
	draftNamedInput       = regexp.MustCompile(`(?:消费|引用|复用|接收|使用|只部署|仅部署|上游|将|把)[^。；;，,\n]{0,60}(?:目录|文件|清单|镜像)`)
	draftSharedImage      = regexp.MustCompile(`(?i)(?:同一(?:个|份|张)?|相同的?)\s*(?:Docker\s*)?镜像`)
	draftArtifactCount    = regexp.MustCompile(`(?i)([0-9]{1,2}|[一二三四五六七八九十两])\s*[份个种项张套]\s*(?:docker\s*|compose\s*)?(镜像|清单|目录|文件)`)
	draftResourceName     = regexp.MustCompile(`(变量集合|变量集|仓库|服务|产物|上游入口|上游执行链|上游)(?:名称)?(?:为|是|[:：])?\s*(?:[「“"\x60〈]([^」”"\x60〉\n]{1,100})[」”"\x60〉]|\s+([a-zA-Z0-9][A-Za-z0-9_./-]{0,99}))`)
	draftNamedVersion     = regexp.MustCompile(`(?:产物版本|固定版本|版本ID|artifactId)\s*[:：=]?\s*([a-fA-F0-9-]{36})\b`)
)

// The history already excludes failed or interrupted USER requests. Stop at
// the first independent request so an unrelated task cannot inherit targets.
func (turn *chatTurn) draftInstructions() []string {
	texts := []string{turn.text}
	if turn.previousDraft != nil {
		return texts
	}
	for i := len(turn.history) - 1; i >= 0 && draftFollowup.MatchString(texts[len(texts)-1]); i-- {
		row := turn.history[i]
		if row["role"] != "USER" || row["id"] == turn.scope.Run {
			continue
		}
		prev := field(row, "content")
		if prev == "" || prev == revokedHistory || prev == unverifiedHistory || draftAnalysisOnly.MatchString(prev) {
			break
		}
		texts = append(texts, prev)
	}
	slices.Reverse(texts)
	return texts
}

func draftCount(s string) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return map[string]int{"一": 1, "二": 2, "两": 2, "三": 3, "四": 4, "五": 5, "六": 6, "七": 7, "八": 8, "九": 9, "十": 10}[s]
}

// A success notification does not establish a deployment dependency.
func requiresDraftSuccess(text string) bool {
	for _, m := range draftAfterSuccess.FindAllStringIndex(text, -1) {
		if draftProducerNegative.MatchString(text[:m[0]]) {
			continue
		}
		if strings.HasSuffix(text[:m[1]], "触发") && strings.HasPrefix(strings.TrimSpace(text[m[1]:]), "通知") {
			continue
		}
		return true
	}
	return false
}

// Natural descriptions can name an existing producer by ID without the
// prefix "上游". These are dependencies, not IDs to put into the canvas.
// Resolve them against the authorized draft before using them as evidence.
func draftSuccessProducers(text string) []string {
	var names []string
	for _, re := range []*regexp.Regexp{draftSuccessTrigger, draftConsumedProducer} {
		if re == draftConsumedProducer && !requiresDraftSuccess(text) {
			continue
		}
		for _, m := range re.FindAllStringSubmatchIndex(text, 10) {
			if draftProducerNegative.MatchString(text[:m[0]]) || strings.HasPrefix(strings.TrimSpace(text[m[1]:]), "通知") {
				continue
			}
			name := strings.TrimSpace(strings.Trim(text[m[2]:m[3]], "「」“”\x60\""))
			if name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

func draftTextCriteria(text string) []draftCriterion {
	var result []draftCriterion
	if draftBranchRouting.MatchString(text) && draftNativeRoutes.MatchString(text) {
		result = append(result, draftCriterion{Kind: "BRANCH_ROUTE", Scope: "全部入口", Label: "按 Git 分支使用独立入口或条件节点"})
	}
	if draftFailureNotice.MatchString(text) {
		result = append(result, draftCriterion{Kind: "FAILURE_NOTIFICATION", Scope: "全部入口", Label: "仅在本链失败时触发独立通知链"})
	}
	add := func(kind, scope, label, match string, count int) {
		result = append(result, draftCriterion{Kind: kind, Scope: scope, Label: label, Match: match, Count: count})
	}
	if m := draftEnvironment.FindStringSubmatch(text); m != nil && !ambiguousDraftTarget(text) {
		add("ENVIRONMENT", "部署入口", "发布到"+m[1]+"环境", "", 0)
	}
	if strings.Contains(text, "只构建") || strings.Contains(text, "仅构建") {
		add("BUILD", "主入口", "执行构建", "", 0)
	}
	if draftOnlyBuild.MatchString(text) {
		add("NO_DEPLOY", "全部入口", "不添加部署步骤", "", 0)
	}
	namedConsumer := len(draftSuccessProducers(text)) > 0 && draftConsumerIntent.MatchString(text)
	success := (namedConsumer || requiresDraftSuccess(text)) && !draftOnlyBuild.MatchString(text)
	hosts := requestedDraftHosts(text)
	crossHost := len(hosts.build.names) > 0 && len(hosts.deploy.names) > 0 && !slices.Equal(hosts.build.names, hosts.deploy.names)
	// Several destinations can consume an existing build even when the
	// producer is only a shorthand. This must not resolve a host by alias.
	fanout := len(hosts.deploy.names) > 1 && strings.Contains(text, "自动部署到") && draftConsumerIntent.MatchString(text) && !draftLocalBuild.MatchString(text)
	separate := success && (namedConsumer || crossHost || fanout || strings.Contains(text, "上游") || strings.Contains(text, "下游") || strings.Contains(text, "分发") || strings.Contains(text, "独立入口") || strings.Contains(text, "成功后触发"))
	standalone := draftSuccessItem.MatchString(text)
	if standalone && draftUpstreamInput.MatchString(text) {
		success, separate = true, true
	}
	if separate {
		add("UPSTREAM_SUCCESS", "部署入口", "构建成功后接收同一上游产物", "UPSTREAM", 0)
	} else if standalone {
		add("UPSTREAM_SUCCESS", "部署入口", "上游成功时触发", "SUCCESS", 0)
	} else if success {
		add("BUILD_BEFORE_DEPLOY", "主入口", "构建成功后再部署", "", 0)
	}
	// Skipping an unchanged revision still permits a build on a new commit.
	intent := draftUnchangedSkip.ReplaceAllString(text, "")
	// "Deploy only once" limits frequency, not the stages before deployment.
	if draftSingleDeploy.MatchString(intent) {
		add("DEPLOY_ONCE", "部署入口", "相同事件只部署一次", "", 0)
		intent = draftSingleDeploy.ReplaceAllString(intent, "部署")
	}
	if draftNoRebuild.MatchString(intent) {
		add("NO_BUILD", "部署入口", "不检出源码或重新构建", "", 0)
	}
	if !draftNegativeParallel.MatchString(text) {
		// A consumer can have its own parallel checks in addition to the
		// producer's parallel build. Keep both requirements in that case.
		local := text
		if separate && draftUpstreamParallel.MatchString(text) {
			add("PARALLEL_JOIN", "上游入口", "核对上游构建的并行分支和汇合", "", 0)
			local = draftUpstreamParallel.ReplaceAllString(text, "")
		}
		if draftPositiveParallel.MatchString(local) {
			add("PARALLEL_JOIN", "主入口", "并行分支全部汇合后再继续", "", 0)
		}
	}
	if strings.Contains(text, "检查通过后") || strings.Contains(text, "检查通过才") || strings.Contains(text, "检查成功后") {
		add("CHECK_BEFORE_DEPLOY", "主入口", "先完成检查，再进入部署", "", 0)
	}
	if requiresPreBuildCheck(text) {
		add("CHECK_BEFORE_BUILD", "主入口", "构建前执行独立检查", "", 0)
	}
	if requiresPostDeployCheck(text) {
		add("CHECK_AFTER_DEPLOY", "部署入口", "部署后执行独立检查", "", 0)
	}
	if branch := draftNamedBranch(text); branch != "" {
		add("BRANCH", "主入口", "检出指定分支 "+branch, branch, 0)
	}
	if requiresReleaseApproval(text) {
		add("RELEASE_APPROVAL", "部署入口", "发布过程中等待人工审批", "", 0)
	}
	cues := draftScheduleCues(text)
	switch {
	case cues.manual && !cues.manualFallback:
		add("MANUAL", "全部入口", "仅手动启动", "", 0)
	case cues.tagEvent:
		pattern := requestedTagPattern(text)
		add("TAG", "主入口", strings.TrimSpace("Git 标签推送 "+pattern), pattern, 0)
	default:
		if cues.hook {
			add("PUSH", "主入口", "分支推送触发", "WEBHOOK", 0)
		}
		if cues.poll {
			add("POLL", "主入口", "轮询仓库变更", "POLL", 0)
		}
		if cues.timer {
			add("TIMER", "主入口", "按时运行", "RUN", 0)
		}
	}
	history := requiresHistoryInput(text) || strings.Contains(text, "回滚") && !negativeHistory.MatchString(text)
	if history {
		add("HISTORY", "部署入口", "选择真实历史版本", "HISTORY", 0)
	}
	if sameHistoryRun(text) || commonBuild.MatchString(text) && strings.Contains(text, "清单") && strings.Contains(text, "镜像") && !strings.Contains(text, "不要求") {
		add("SAME_RUN", "部署入口", "清单和镜像等产物来自同一构建", "", 0)
	}
	if m := draftNamedVersion.FindStringSubmatch(text); m != nil && agentPolicyID(m[1]) {
		add("FIXED", "部署入口", "使用指定历史版本", strings.ToLower(m[1]), 0)
	}
	if !strings.Contains(text, "至少") && !strings.Contains(text, "最多") && !strings.Contains(text, "不超过") {
		if matches := exactOutputs.FindAllStringSubmatch(text, 2); len(matches) == 1 {
			n := draftCount(matches[0][3])
			add("OUTPUTS", "主入口", fmt.Sprintf("登记 %d 项产物", n), "", n)
		}
		scope := "主入口"
		if history || success || strings.Contains(text, "同一构建") || strings.Contains(text, "同一次构建") || strings.Contains(text, "仅部署") {
			scope = "部署入口"
		}
		hasImage, hasManifest := false, false
		for _, m := range draftArtifactCount.FindAllStringSubmatchIndex(text, 10) {
			noun := text[m[4]:m[5]]
			// A count attached to an inspection describes the files to check.
			if noun == "文件" && draftFileInspection.MatchString(text[:m[0]]) {
				continue
			}
			n := draftCount(text[m[2]:m[3]])
			kind := map[string]string{"镜像": "DOCKER_IMAGE", "清单": "MANIFEST", "目录": "DIRECTORY", "文件": "FILE"}[noun]
			hasImage = hasImage || kind == "DOCKER_IMAGE"
			hasManifest = hasManifest || kind == "MANIFEST"
			add("ARTIFACT_KIND", scope, fmt.Sprintf("%d 项%s产物", n, noun), kind, n)
		}
		if !hasManifest && draftManifest.MatchString(text) && (history || success || commonBuild.MatchString(text)) && !strings.Contains(text, "不需要清单") {
			add("ARTIFACT_KIND", scope, "绑定 Compose 清单", "MANIFEST", 0)
		}
		// Building an image alongside a directory does not imply that a
		// downstream deploying the directory also needs the image.
		consumer := text
		if separate {
			if _, after, ok := strings.Cut(text, "成功"); ok && draftNamedInput.MatchString(after) {
				consumer = after
			}
		}
		if separate && draftSharedImage.MatchString(consumer) {
			result = append(result, draftCriterion{Kind: "UPSTREAM_IMAGE", Scope: "部署入口", Label: "各路消费上游登记的同一镜像", Match: "DOCKER_IMAGE", Shared: true})
		} else if !hasImage && separate && strings.Contains(consumer, "镜像") {
			add("UPSTREAM_IMAGE", "部署入口", "消费上游登记的镜像", "DOCKER_IMAGE", 0)
		}
	}
	return result
}

func draftTriggerCriterion(kind string) bool {
	return slices.Contains([]string{"PUSH", "TAG", "TIMER", "POLL", "MANUAL", "UPSTREAM_SUCCESS", "PRODUCER"}, kind)
}

func mergeDraftCriteria(prev, next []draftCriterion) []draftCriterion {
	// A correction replaces just the corresponding family of requirements.
	refresh := map[string]bool{}
	for _, c := range next {
		refresh[c.Kind] = true
	}
	prev = slices.DeleteFunc(prev, func(c draftCriterion) bool {
		return refresh[c.Kind] || refresh["MANUAL"] && draftTriggerCriterion(c.Kind) || c.Kind == "MANUAL" && slices.ContainsFunc(next, func(n draftCriterion) bool { return draftTriggerCriterion(n.Kind) })
	})
	return append(prev, next...)
}

// Resolve a named item against the same permitted, bounded projection used
// by list_project_resources. Never fall back to guessing a similarly named ID.
func (turn *chatTurn) namedDraftCriteria(q *request, project, text string, scopes map[string]proposalScope) ([]draftCriterion, error) {
	explicit := draftSuccessProducers(text)
	producers := slices.Clone(explicit)
	var matches [][]string
	for _, index := range draftResourceName.FindAllStringIndex(text, 40) {
		m := draftResourceName.FindStringSubmatch(text[index[0]:index[1]])
		if !strings.HasPrefix(m[1], "上游") {
			matches = append(matches, m)
			continue
		}
		// In "使用上游 site-dist 目录", site-dist names the artifact.
		if draftProducerNegative.MatchString(text[:index[0]]) || draftSuccessNotice.MatchString(text[index[1]:]) || m[1] == "上游" && draftProducerArtifact.MatchString(text[index[1]:]) {
			continue
		}
		if name := m[2] + m[3]; !slices.Contains(producers, name) {
			producers = append(producers, name)
		}
	}
	var result []draftCriterion
	for _, name := range producers {
		c, err := turn.namedDraftProducer(q, project, name, scopes)
		if err != nil {
			return nil, err
		}
		if slices.Contains(explicit, name) {
			c.Match = "SUCCESS"
			c.Label = "指定上游成功时触发"
		}
		result = append(result, c)
	}
	if len(matches) == 0 {
		return result, nil
	}
	var resources object
	if checkToolScope(scopes, "get_project", project, nil, nil) == nil {
		action := "get_project"
		if field(turn.page, "kind") == "" && checkToolScope(scopes, "list_project_resources", project, nil, nil) == nil {
			action = "list_project_resources"
		}
		value, err := turn.projectTool(q, project, action, scopes)
		if err != nil {
			return nil, err
		}
		resources = obj(value)
	}
	for _, m := range matches {
		name := m[2] + m[3]
		kind := map[string]string{"仓库": "repositories", "服务": "services", "变量集合": "environmentSets", "变量集": "environmentSets", "产物": "artifacts"}[m[1]]
		list, _ := resources[kind].([]object)
		c := draftCriterion{Kind: kind, Scope: "主入口", Label: "绑定指定" + m[1], Count: 1}
		if kind == "services" {
			c.Scope = "部署入口"
		}
		if len(list) < 200 {
			for _, row := range list {
				if row["name"] == name || row["slug"] == name {
					c.IDs = append(c.IDs, field(row, "id"))
				}
			}
		}
		if len(c.IDs) != 1 {
			c.IDs = nil
		}
		result = append(result, c)
	}
	return result, nil
}

// A published dependency is evidence about an existing release, never a
// draft ID or evidence that this newly proposed rule is already effective.
func (turn *chatTurn) namedDraftProducer(q *request, project, name string, scopes map[string]proposalScope) (draftCriterion, error) {
	c := draftCriterion{Kind: "PRODUCER", Scope: "部署入口", Label: "使用指定上游入口", Count: 1}
	if turn.page["kind"] == "REPOSITORY" || checkToolScope(scopes, "list_execution_flows", project, nil, nil) != nil {
		return c, nil
	}
	def, err := q.triggerDefinition(project, 0, true)
	if err != nil {
		return c, err
	}
	for _, v := range items(def["flows"]) {
		flow := obj(v)
		if flow["model"] != "FLOW_V2" || (flow["name"] != name && flow["id"] != name) || !visibleAgentFlow(flow, turn.page) {
			continue
		}
		start := findObject(items(flow["nodes"]), "type", "START")
		var repos []string
		for _, src := range items(at(start, "start", "sources")) {
			repos = append(repos, field(obj(src), "repositoryId"))
		}
		if checkToolScope(scopes, "list_execution_flows", project, nil, repos) == nil {
			c.IDs = append(c.IDs, field(flow, "id"))
		}
	}
	if len(c.IDs) != 1 {
		c.IDs = nil
		return c, nil
	}
	c.Context = "草稿已核对，发布状态待确认"
	published, err := turn.publishedFlowIndex(q, project, scopes)
	if err != nil {
		return c, err
	}
	entries, _ := published.([]object)
	for _, entry := range entries {
		if entry["id"] == c.IDs[0] {
			c.Context = "已核对草稿和发布版"
		}
	}
	for _, entry := range entries {
		triggers, _ := entry["publishedTriggers"].([]object)
		for _, rule := range triggers {
			if rule["kind"] == "UPSTREAM" && rule["upstreamFlowId"] == c.IDs[0] && rule["upstreamStatus"] == "SUCCESS" {
				switch {
				case rule["enabled"] == true:
					c.Context = "发布版已有启用的成功关联，采用前请核对是否重复"
					return c, nil
				case rule["requiresAuthorization"] == true:
					c.Context = "发布版已有待授权的成功关联"
				default:
					c.Context = "发布版已有暂停的成功关联"
				}
			}
		}
	}
	return c, nil
}

func (turn *chatTurn) collectDraftCriteria(q *request, project string, scopes map[string]proposalScope, targets draftHostRequest) ([]draftCriterion, error) {
	criteria := turn.earlierDraftCriteria()
	for _, text := range turn.draftInstructions() {
		named, err := turn.namedDraftCriteria(q, project, text, scopes)
		if err != nil {
			return nil, err
		}
		if m := commonBuild.FindStringIndex(text); m != nil && optionalBuild.MatchString(text[:m[0]]) {
			criteria = slices.DeleteFunc(criteria, func(c draftCriterion) bool { return c.Kind == "SAME_RUN" })
		}
		criteria = mergeDraftCriteria(criteria, append(draftTextCriteria(text), named...))
	}
	if targets.runtime || len(targets.build.names)+len(targets.deploy.names) > 0 {
		criteria = slices.DeleteFunc(criteria, func(c draftCriterion) bool {
			return c.Kind == "RUNTIME" || c.Kind == "SERVERS" && (targets.runtime || c.Scope == "主入口" && len(targets.build.names) > 0 || c.Scope == "部署入口" && len(targets.deploy.names) > 0)
		})
	}
	for _, target := range []struct {
		scope string
		set   draftHostSet
	}{{"主入口", targets.build}, {"部署入口", targets.deploy}} {
		if n := len(target.set.names); n > 0 {
			criteria = append(criteria, draftCriterion{Kind: "SERVERS", Scope: target.scope, Label: fmt.Sprintf("绑定指定的 %d 台服务器", n), Count: n, IDs: target.set.ids})
		}
	}
	if targets.runtime {
		criteria = append(criteria, draftCriterion{Kind: "RUNTIME", Scope: "全部入口", Label: "运行时选择服务器"})
	}
	return criteria, nil
}

func (turn *chatTurn) earlierDraftCriteria() []draftCriterion {
	if turn.previousDraft == nil {
		return nil
	}
	var checks []draftCheck
	if json.Unmarshal([]byte(encode(at(turn.previousDraft, "definition", "requirements"))), &checks) != nil {
		return nil
	}
	var criteria []draftCriterion
	edit := draftEdit.FindStringSubmatch(turn.text)
	for _, check := range checks {
		if check.Origin != "USER" {
			continue
		}
		if edit != nil {
			key := edit[2]
			if key == "serverIds" && (check.Kind == "RUNTIME" || check.Kind == "SERVERS" && check.Scope == "主入口") || key == "ref" && check.Kind == "BRANCH" || key == "triggers" && draftTriggerCriterion(check.Kind) || key == "serviceId" && check.Kind == "services" || key == "artifactInputs" && check.Kind == "FIXED" {
				continue
			}
		}
		criteria = append(criteria, check.draftCriterion)
	}
	return criteria
}

func (turn *chatTurn) sameDraftRun() bool {
	same := slices.ContainsFunc(turn.earlierDraftCriteria(), func(c draftCriterion) bool { return c.Kind == "SAME_RUN" })
	for _, text := range turn.draftInstructions() {
		if commonBuild.MatchString(text) {
			same = slices.ContainsFunc(draftTextCriteria(text), func(c draftCriterion) bool { return c.Kind == "SAME_RUN" })
		}
	}
	return same
}

// An ordinary readiness check may be part of deployCommand. Only require a
// separate node if the prompt explicitly asks for that ordering and shape.
const independentDraftNode = `(?:用|使用|通过|建|做|创建|设置|执行|进行)?(?:单独|独立)(?:的|一个)?(?:步骤|节点)?(?:执行|进行|来)?`
const independentDraftCheck = independentDraftNode + `(?:检查|验证|校验)`

var (
	draftFileInspection = regexp.MustCompile(`(?:检查|验证|校验)(?:一下)?(?:工作区|仓库|源码目录)?(?:中|内|下)?的?\s*$`)
	draftAfterDeploy    = regexp.MustCompile(`(?:单独|独立)(?:的|一个)?后置(?:步骤|节点|检查|验证|校验)|` +
		`(?:部署|发布|上线)(?:成功)?后(?:再)?` + independentDraftNode + `(?:检查|验证|校验|健康检查|探活)|` +
		`(?:单独|独立)的?(?:部署|发布)后(?:检查|验证|校验|健康检查|探活)`)
	draftSkipCheck   = regexp.MustCompile(`(?:不需要|不用|无需|不要|不再|禁止|取消|跳过|不必|不)(?:再|做|设置|添加|创建|使用|用|安排|在|(?:部署|发布|上线)(?:成功)?后|\s)*$`)
	draftBeforeBuild = regexp.MustCompile(`(?:构建|编译|打包)前(?:先)?` + independentDraftCheck +
		`|先` + independentDraftCheck + `[^；;！!\n]{0,100}?(?:[。，,]\s*(?:接着|随后|再|然后|才)?|再|然后|才|接着|随后)\s*(?:构建|编译|打包)`)
)

func requiresPreBuildCheck(text string) bool   { return explicitDraftCheck(text, draftBeforeBuild) }
func requiresPostDeployCheck(text string) bool { return explicitDraftCheck(text, draftAfterDeploy) }

func explicitDraftCheck(text string, pattern *regexp.Regexp) bool {
	for _, m := range pattern.FindAllStringIndex(text, -1) {
		if !draftSkipCheck.MatchString(text[:m[0]]) {
			return true
		}
	}
	return false
}
