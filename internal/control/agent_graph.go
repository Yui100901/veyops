package control

import (
	"regexp"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/google/uuid"
)

const draftGraphTool = "draft_execution_graph"

// Only static input guidance can be passed back to the model. Never include
// supplied values, authorization failures or errors from resource lookups.
type draftInputHint string

func (h draftInputHint) Error() string { return string(h) }

var agentServiceTypes = []string{"WEB", "API", "WORKER", "SCHEDULED_JOB", "STATIC_SITE", "DOCKER_SERVICE", "CUSTOM"}

// The worker uses /bin/sh -c, even for commands with a bash shebang.
// Only check the first statement. A later occurrence can belong to a
// conditional, an explicitly launched shell, or a here-document.
var agentPipefailStart = regexp.MustCompile(`^set[ \t]+(?:-[a-zA-Z]+[ \t]+)*-[a-zA-Z]*o[ \t]+pipefail(?:[ \t]*($|;)|[ \t]+#)`)

func startsWithPipefail(command string) bool {
	for line := range strings.Lines(command) {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			return agentPipefailStart.MatchString(line)
		}
	}
	return false
}

func agentGraphIDs(input object, key string) ([]string, error) {
	if _, ok := input[key]; !ok {
		return []string{}, nil
	}
	ids, err := fileIDs(input[key], true)
	if err != nil {
		return nil, err
	}
	for i, v := range ids {
		if items(input[key])[i] != v {
			return nil, reject(400, "请填写有效的资源 ID")
		}
	}
	return ids, nil
}

func (turn *chatTurn) graphSuggestion(q *request, args object, scopes map[string]proposalScope) (object, error) {
	if draftAnalysisOnly.MatchString(turn.text) {
		return nil, reject(400, "仅分析请求不能生成草稿")
	}
	// Template defaults and local patches must not mutate the caller's
	// original arguments or detach nested rules from subsequent retries.
	args, err := parseObject(encode(args))
	if err != nil || args == nil {
		return nil, draftInputHint("请提交有效的草稿参数。")
	}
	if turn.draftRepair != nil {
		if err := turn.draftRepair.patch(args); err != nil {
			return nil, err
		}
	}
	advice, err := turn.prepareDraftTemplate(q, args, scopes)
	if err != nil {
		return nil, err
	}
	project := field(args, "projectId")
	if !known(args, "projectId", "name", "repositoryId", "ref", "serviceId", "newService", "serverIds", "environmentSetIds", "artifactIds", "newArtifacts", "installCommand", "buildCommand", "dockerfilePath", "deployCommand", "sourceReview", "sourceDotenv", "parallel", "condition", "steps", "artifactInputs", "additionalSources", "imageSlug", "triggers", "downstream", "preBuildChecks", "postDeployChecks") {
		return nil, draftInputHint("含有未支持的字段，请只提交工具声明的参数，单独说明无法配置的步骤。")
	}
	if !agentPolicyID(project) || !stringField(args, "name", 1, 100, false) || strings.TrimSpace(field(args, "name")) == "" {
		return nil, draftInputHint("projectId 需要项目 UUID，name 须为 1 到 100 个字符的非空名称。")
	}
	if encodedModelData(args, turn.route.redactions...) != encode(args) {
		return nil, draftInputHint("草稿参数不能包含凭据，请改用环境变量引用。")
	}
	for _, k := range []string{"repositoryId", "serviceId"} {
		if args[k] != nil && !agentPolicyID(field(args, k)) {
			return nil, draftInputHint(k + " 需要已登记资源的 UUID，不使用时请省略。")
		}
	}
	for _, k := range []string{"installCommand", "buildCommand", "dockerfilePath", "deployCommand"} {
		if args[k] != nil {
			if err := checkDraftCommand(args, k, ""); err != nil {
				return nil, err
			}
		}
	}
	if !stringField(args, "imageSlug", 1, 255, true) || args["imageSlug"] != nil && args["dockerfilePath"] == nil {
		return nil, draftInputHint("imageSlug 只能用于对应的 Dockerfile 构建。")
	}
	if _, ok := args["sourceReview"].(bool); !ok && args["sourceReview"] != nil {
		return nil, draftInputHint("sourceReview 只能填 true 或 false。")
	}
	servers, err := agentGraphIDs(args, "serverIds")
	if err != nil {
		return nil, draftInputHint("serverIds 仅可填写不重复的服务器 UUID 数组，未指定服务器时请省略。")
	}
	targets, err := turn.resolveDraftHosts(q, args, scopes)
	if err != nil {
		return nil, err
	}
	if draftEnvironment.MatchString(turn.text) && len(targets.build.names)+len(targets.deploy.names) == 0 && len(servers) > 0 && turn.previousDraft == nil && !chosenBuiltin.MatchString(turn.text) {
		return nil, draftInputHint("仅提供环境名时不能推断固定主机，请留空 serverIds 并提示运行时选择。")
	}
	servers, err = targets.fillSingle(args, servers)
	if err != nil {
		return nil, err
	}
	sets, err := agentGraphIDs(args, "environmentSetIds")
	if err != nil || len(sets) > 40 {
		return nil, draftInputHint("environmentSetIds 仅可填写不重复的变量集合 UUID 数组，最多 40 项。")
	}
	outputs, err := agentGraphIDs(args, "artifactIds")
	if err != nil {
		return nil, draftInputHint("artifactIds 仅可填写不重复的已登记产物 UUID 数组，新产物请用 newArtifacts。")
	}
	if args["newArtifacts"] != nil && items(args["newArtifacts"]) == nil || len(outputs)+len(items(args["newArtifacts"])) > 20 {
		return nil, draftInputHint("newArtifacts 须为数组，与 artifactIds 合计最多 20 项。")
	}
	svc, repo := field(args, "serviceId"), field(args, "repositoryId")
	if svc != "" && args["newService"] != nil || repo == "" && args["ref"] != nil {
		return nil, draftInputHint("serviceId 与 newService 不能同时填写。指定 ref 时必须选择 repositoryId。")
	}
	cues := draftScheduleCues(turn.text)
	pattern := requestedTagPattern(turn.text)
	// A field-only edit may retain a tag rule covered by the original
	// reviewed receipt. A trigger edit must supply fresh explicit intent.
	if turn.previousDraft != nil && advice["changed"] != "triggers" {
		for _, c := range turn.earlierDraftCriteria() {
			if c.Kind == "TAG" && !cues.manual {
				cues.tagEvent, cues.tagOnly, pattern = true, true, c.Match
			}
		}
	}
	if cues.manual && (len(items(args["triggers"])) > 0 || len(items(args["downstream"])) > 0) {
		return nil, draftInputHint("用户要求手动触发。请省略 triggers 和自动下游 downstream。")
	}
	tagRule := false
	for _, raw := range items(args["triggers"]) {
		rule := obj(raw)
		if rule["tagPattern"] != nil {
			if !cues.tagEvent || rule["kind"] != "WEBHOOK" {
				return nil, draftInputHint("只有明确要求 Git 标签事件时才能使用标签 Webhook。")
			}
			if pattern != "" && rule["tagPattern"] != pattern {
				return nil, draftInputHint("请按用户指定的 Git 标签范围填写 tagPattern=" + pattern + "，不要扩大或改变范围。")
			}
			tagRule = true
		} else if cues.tagOnly && draftSourceRule(rule) {
			return nil, draftInputHint("不能将 Git 标签事件替换成分支推送或源码轮询。请核对标签 Webhook 的 tagPattern。")
		}
	}
	if err = turn.inferDraftProducer(q, args, scopes); err != nil {
		return nil, err
	}
	binding, err := draftBindings(args, servers, sets, outputs)
	if err != nil {
		return nil, err
	}
	sameRun := turn.sameDraftRun()
	if sameRun && len(items(binding["fixedArtifacts"])) > 1 {
		binding["sameBuild"] = true
	}
	candidates, err := draftArtifactSpecs(items(args["newArtifacts"]))
	if err != nil {
		return nil, err
	}
	grant, err := q.graphGrantForDraft(project, ownedConversation{page: turn.page, project: turn.project}, binding, scopes, candidates)
	if err == errMissingDraftUpstream {
		return nil, turn.missingProducerHint("请从 list_execution_flows 中选择草稿中已有的上游入口。")
	}
	if err == errMixedDraftVersions {
		return nil, draftInputHint("同批历史版本须来自同一构建运行。请按相同 runId 逐项核对 FIXED，缺少匹配版本时说明缺项，不能混用。")
	}
	if err == errMissingDraftVersion {
		return nil, draftInputHint("版本不存在或已失效。请通过 list_project_resources 核对定义与版本，禁止猜测版本 ID。")
	}
	if err == errUnregisteredBinding {
		return nil, draftInputHint("请用 list_project_resources 核对 serviceId、artifactIds 和 environmentSetIds。不能引用未采用草稿的新资源 ID。依赖尚未登记时保留已有候选并说明缺项。")
	}
	if err != nil {
		return nil, err
	}
	if err = grant.checkExcludedHosts(turn.text, args, servers); err != nil {
		return nil, err
	}
	config := object{"execution": object{}}
	if len(servers) > 0 {
		config["execution"] = object{"serverIds": servers}
	}
	if len(sets) > 0 {
		entries := []any{}
		for _, id := range sets {
			entries = append(entries, object{"kind": "SET", "environmentSetId": id})
		}
		config["environmentEntries"] = entries
	}
	def := object{"kind": "DRAFT"}
	if args["newService"] != nil {
		v := obj(args["newService"])
		if !known(v, "name", "slug", "serviceType", "port", "protocol") || !stringField(v, "name", 1, 100, false) || !resourceSlug.MatchString(field(v, "slug")) || !slices.Contains(agentServiceTypes, field(v, "serviceType")) {
			return nil, draftInputHint("newService 需要 name、serviceType 和 slug。slug 最多 63 位，以小写字母或数字开头，仅允许小写字母、数字和短横线。")
		}
		svc = uuid.NewString()
		entry := object{"id": svc, "slug": v["slug"], "name": v["name"], "serviceType": v["serviceType"]}
		if v["port"] != nil || v["protocol"] != nil {
			port, ok := v["port"].(float64)
			protocol := "http"
			if v["protocol"] != nil {
				protocol = field(v, "protocol")
			}
			if !ok || port < 1 || port > 65535 || port != float64(int(port)) || protocol != "http" && protocol != "https" {
				return nil, draftInputHint("newService 的 port 必须是 1 到 65535 之间的整数，protocol 只支持 http 或 https。不确定时同时省略两项。")
			}
			entry["ports"] = []object{{"port": port, "protocol": protocol}}
		}
		def["proposedService"] = entry
	}
	if svc != "" {
		config["release"] = object{"serviceId": svc}
	}
	var graph agentFlow
	add := graph.add
	start := add("START", field(args, "name"))
	start["start"] = config
	def["startId"] = start["id"]
	sources, err := turn.draftSources(q, args, def)
	if err != nil {
		return nil, err
	}
	if repo != "" {
		config["sources"] = sources
		add("CHECKOUT", "取得源码")
	}
	if value, ok := args["sourceDotenv"]; ok {
		use, valid := value.(bool)
		if !valid || use && (repo == "" || !strings.Contains(turn.text, ".env") && at(turn.previousDraft, "definition", "templateAdvice", "parameters", "sourceDotenv") != true) {
			return nil, draftInputHint("sourceDotenv 只能是布尔值，仅在指定仓库且明确要求加载 .env 时设为 true。")
		}
		if use {
			// Store only the checkout-relative reference. File contents are
			// resolved by the worker, never read during draft generation.
			config["environmentEntries"] = append(items(config["environmentEntries"]), object{"kind": "FILE", "sourceId": "source", "path": ".env"})
		}
	}
	if args["sourceReview"] == true {
		if repo == "" {
			return nil, draftInputHint("源码审核须先选择仓库。")
		}
		add("SOURCE_REVIEW", "源码审核")
	}
	if err = graph.checks(args, "preBuildChecks"); err != nil {
		return nil, err
	}
	builds := draftBuilds{directory: grant.directory, images: map[string]string{}}
	build := selectFields(args, "installCommand", "buildCommand", "dockerfilePath")
	if len(build) > 0 {
		if err = builds.build(&graph, "构建", build, field(args, "imageSlug")); err != nil {
			return nil, err
		}
	}
	if err = builds.stages(&graph, args, config); err != nil {
		return nil, err
	}
	if len(items(args["preBuildChecks"])) > 0 && !slices.ContainsFunc(graph.nodes, func(n object) bool { return n["operation"] == "BUILD" }) {
		return nil, draftInputHint("独立的构建前检查需要同一入口的 BUILD 节点。")
	}
	var deployments []string
	if args["deployCommand"] != nil {
		deploy := add("SHELL", "部署命令")
		deploy["shell"] = object{"command": args["deployCommand"]}
		deployments = append(deployments, field(deploy, "id"))
	} else if len(build) == 0 && len(items(args["parallel"])) == 0 && len(items(args["steps"])) == 0 && args["condition"] == nil {
		return nil, draftInputHint("至少提供一个构建、分支、步骤或部署命令。")
	}
	if err = graph.checks(args, "postDeployChecks"); err != nil {
		return nil, err
	}
	var artifacts draftArtifacts
	if err = artifacts.collect(args, grant, outputs, builds, candidates); err != nil {
		return nil, err
	}
	// A prompt may be ambiguous. Give the model a chance to correct a
	// mismatch once, then keep the review note rather than exhausting the
	// turn. This does not relax the structural or permission checks below.
	notes := []string{}
	if err = checkDraftIntent(turn.text, args, artifacts); err != nil {
		notes = append(notes, err.Error())
	}
	if hint := reviewToolCall(migrationTool(turn.text), graph.nodes); hint != "" {
		notes = append(notes, hint)
	}
	if q.user.Role == "ADMIN" {
		if missing := cues.missing(items(args["triggers"]), repo != ""); missing != "" {
			notes = append(notes, missing)
		}
	}
	// Include other corrections in the same response. A script or a note
	// cannot stand in for a version selector, even on a second attempt.
	missingHistory := requiresHistoryInput(turn.text) && !artifacts.hasHistoryInput()
	if missingHistory {
		notes = append(notes, "历史部署缺少产物输入。已有产物用 artifactInputs 的 RUN_PARAMETER，指定版本须核实后用 FIXED。允许新增时，缺少的定义逐项写入 newArtifacts 并设置 source=RUN_PARAMETER。普通路径或环境变量无法选择版本。")
	}
	if missingHistory || len(notes) > 0 && !turn.reviewedDraftIntent {
		turn.reviewedDraftIntent = true
		return nil, draftInputHint(strings.Join(notes, " "))
	}
	if len(targets.build.names) > len(targets.build.ids) || len(targets.deploy.names) > len(targets.deploy.ids) {
		notes = append(notes, "无法唯一核实指定的执行目标，请确认授权范围内的服务器全名及连接配置。")
	}
	if len(candidates) > len(artifacts.proposed) {
		notes = append(notes, "已复用项目中标识、名称、类型和路径一致的产物定义，未重复创建。")
	}
	if cues.tagEvent && !tagRule {
		notes = append(notes, "Git 标签推送尚未绑定，请核对仓库及标签规则。")
	}
	if hint := cues.reviewNote(); hint != "" {
		notes = append(notes, hint)
	}
	def["proposedArtifacts"] = artifacts.proposed
	if len(grant.names) > 0 {
		def["artifactSlugs"] = grant.names
	}
	config["artifacts"] = artifacts.inputs
	add("END", "完成")["finish"] = object{"workspaceRetention": "KEEP_ON_FAILURE", "artifacts": artifacts.outputs}
	canvas, err := graph.canvas()
	if err != nil {
		return nil, err
	}
	rules := []object{}
	upstream := false
	for _, v := range items(args["triggers"]) {
		rule, err := draftRuleFields(obj(v), field(start, "id"), sources)
		if err != nil {
			return nil, err
		}
		upstream = upstream || rule["kind"] == "UPSTREAM"
		rules = append(rules, rule)
	}
	if !upstream && slices.ContainsFunc(artifacts.inputs, func(x object) bool { return x["source"] == "UPSTREAM" }) {
		notes = append(notes, "上游产物尚未绑定成功触发规则，请在触发器管理中关联生产入口。")
	}
	if slices.ContainsFunc(artifacts.proposed, func(x object) bool { return x["source"] == "RUN_PARAMETER" }) {
		notes = append(notes, "新产物定义没有历史版本。请先构建并登记版本，再从运行参数选择。")
	}
	if sameRun && len(artifacts.inputs) > 1 && slices.ContainsFunc(artifacts.inputs, func(x object) bool { return x["source"] == "RUN_PARAMETER" }) {
		notes = append(notes, "存在运行时待选版本，请在运行参数中核对所有历史产物来自同一次构建。")
	}
	if len(notes) > 0 {
		def["notes"] = notes
	}
	base := max(1, len(items(args["parallel"])), len(items(at(args, "condition", "cases")))+1)
	childRules, err := artifacts.downstream(canvas, items(args["downstream"]), svc, base)
	if err != nil {
		return nil, err
	}
	rules = append(rules, childRules...)
	defaultLinkedSources(canvas, rules)
	normalized, err := graphdraft.DraftFields(object{"canvas": canvas})
	if err != nil {
		return nil, draftInputHint("请检查步骤名称、相对路径、来源和分支配置。只使用工具支持的节点和字段。")
	}
	compiled, err := graphdraft.CompilePublication(normalized)
	if err != nil {
		return nil, draftInputHint("执行图未通过发布校验。请核对源码引用、构建命令、Dockerfile 路径与登记产物的对应关系。")
	}
	if err = grant.validateDraft(compiled, binding, artifacts); err != nil {
		return nil, err
	}
	if err = q.previewDraftRules(project, rules, compiled); err != nil {
		return nil, err
	}
	if len(rules) > 0 {
		def["triggers"] = rules
	}
	def["canvas"] = canvas
	criteria, err := turn.collectDraftCriteria(q, project, scopes, targets)
	if err != nil {
		return nil, err
	}
	if len(criteria) != 0 {
		// A manual run can pin the exact commit inspected on the named
		// branch. A raw SHA or a different repository cannot prove this.
		if len(sources) == 1 && at(sources[0], "ref", "kind") == "COMMIT" {
			evidence := turn.analyzed[repo]
			for i, c := range criteria {
				if c.Kind == "BRANCH" && c.Match == evidence.branch && evidence.sha != "" && at(sources[0], "ref", "value") == evidence.sha {
					criteria[i].Commit, criteria[i].IDs = evidence.sha, []string{repo}
				}
			}
		}
		for _, rule := range childRules {
			if edge := findObject(items(canvas["edges"]), "from", field(rule, "flowId")); edge != nil {
				deployments = append(deployments, field(edge, "to"))
			}
		}
		if len(deployments) > 0 {
			def["deploymentNodeIds"] = deployments
		}
		checks := newDraftReview(canvas, rules, grant.resources["ARTIFACT_DEFINITION"], binding, deployments).inspect(criteria)
		if turn.draftRepair != nil && !turn.draftRepair.improved(checks) {
			return nil, draftInputHint("本次修改未减少缺项或影响了已满足条件，保留原候选。")
		}
		def["requirements"] = checks
	}
	if advice != nil {
		def["templateAdvice"] = advice
		rememberDraftParameters(advice, args, def, servers)
		if def["requirements"] != nil && nextDraftRepair(object{"definition": def}) != nil {
			advice["canRepair"] = true
		}
	}
	return object{"type": "PROJECT_GRAPH", "projectId": project, "draftOnly": true, "serverIds": servers, "definition": def, "binding": binding, "resourceKey": grant.key}, nil
}
