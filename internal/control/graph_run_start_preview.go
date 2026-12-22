package control

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/depcache"
	"github.com/Yui100901/veyops/internal/flowsteps"
	"github.com/Yui100901/veyops/internal/graphadvance"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// GraphRunnerService hashes JSON with locale-sorted keys at every depth.
// A preview created before a cutover must still bind the same frozen target.
func graphRunDigest(value any) string {
	order := collate.New(language.AmericanEnglish)
	var out strings.Builder
	var write func(any)
	write = func(value any) {
		switch v := value.(type) {
		case object:
			out.WriteByte('{')
			keys := slices.SortedFunc(maps.Keys(v), order.CompareString)
			for i, k := range keys {
				if i != 0 {
					out.WriteByte(',')
				}
				out.WriteString(jsJSON(k))
				out.WriteByte(':')
				write(v[k])
			}
			out.WriteByte('}')
		case []any:
			out.WriteByte('[')
			for i, item := range v {
				if i != 0 {
					out.WriteByte(',')
				}
				write(item)
			}
			out.WriteByte(']')
		default:
			out.WriteString(jsJSON(v))
		}
	}
	write(value)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(out.String())))
}

func controlRunUnavailable() error {
	return reject(503, "此执行流需要原执行服务完成目标、工作区或交付核验")
}

// Replays still need the same published FLOW_V2 contract, but an accepted
// run is bound to its own version even if it has since been retired.
func (q *request) currentRunPublication(in graphStart, replay bool) (*controlRunPlan, error) {
	return q.entryPublication(in, replay, false)
}
func (q *request) entryPublication(in graphStart, replay, simulate bool) (*controlRunPlan, error) {
	graph, err := q.graphRowFor(in.project)
	if err != nil {
		return nil, err
	}
	if in.defaults && !replay && graph["publishedVersion"] != in.version {
		return nil, reject(409, "已发布版本已变化，请刷新后运行")
	}
	var raw string
	var retired sql.NullInt64
	err = q.row("select definition_json,retired_at from execution_graph_versions where graph_id=? and version=? and operation_plan_version_id is null", graph["id"], in.version).Scan(&raw, &retired)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "项目执行图发布版本不存在")
	}
	if err != nil {
		return nil, err
	}
	if retired.Valid && !replay {
		return nil, reject(409, "该执行图版本已停用")
	}
	def, err := unmarshalGraph(raw)
	if err != nil {
		return nil, err
	}
	flow := findObject(items(def["flows"]), "id", in.flowID)
	if flow == nil {
		return nil, reject(404, "此版本中没有该执行流")
	}
	if flow["model"] != "FLOW_V2" || at(def, "canvas", "model") != "FLOW_V2" {
		return nil, reject(409, "此执行流使用旧版编排，请发布简化执行链（FLOW_V2）后运行")
	}
	if !simulate {
		if e := q.checkEntry(in, flow, graph); e != nil {
			return nil, e
		}
	}
	if issues := q.stepIssues(flow, true); len(issues) > 0 {
		return nil, graphCandidateRejected(issues[0])
	}
	// Older publications may predate the name check. Reject them before
	// writing flow_name or a node name to a PostgreSQL text column.
	if strings.ContainsRune(field(flow, "name"), 0) {
		return nil, reject(400, "执行流名称不能包含空字符")
	}
	for _, n := range items(flow["nodes"]) {
		if strings.ContainsRune(field(obj(n), "name"), 0) {
			return nil, reject(400, "节点名称不能包含空字符")
		}
	}
	return &controlRunPlan{flow: flow, graphID: field(graph, "id")}, nil
}

func (q *request) prepareControlRun(in graphStart, commit bool) (*controlRunPlan, error) {
	result, err := q.currentRunPublication(in, false)
	if err != nil {
		return nil, err
	}
	flow := result.flow
	nodes := items(flow["nodes"])
	start := findObject(nodes, "type", "START")
	fixed := frozenServerIDs(flow, nil)
	if in.defaults && len(fixed) != 1 && !platformEntry(flow, in) {
		return &controlRunPlan{confirm: object{"outcome": "NEEDS_CONFIRMATION", "version": in.version, "nodeId": start["id"], "reason": "请先确认本次运行的执行服务器"}}, nil
	}
	if in.defaults {
		if len(sceneRolesIn(flow)) > 0 {
			return &controlRunPlan{confirm: object{"outcome": "NEEDS_CONFIRMATION", "version": in.version, "nodeId": start["id"], "reason": "请先选择场景并预览目标"}}, nil
		}
		if op := findObject(nodes, "type", "FLOW_CALL"); op != nil {
			return &controlRunPlan{confirm: object{"outcome": "NEEDS_CONFIRMATION", "version": in.version, "nodeId": op["id"], "reason": "请先核对项目操作版本、参数和目标"}}, nil
		}
		if action := findObject(nodes, "type", "RESOURCE_ACTION"); action != nil {
			return &controlRunPlan{confirm: object{"outcome": "NEEDS_CONFIRMATION", "version": in.version, "nodeId": action["id"], "reason": "请先预览资源目标与操作策略"}}, nil
		}
		if review := findObject(nodes, "type", "SOURCE_REVIEW"); review != nil {
			return &controlRunPlan{confirm: object{"outcome": "NEEDS_CONFIRMATION", "version": in.version, "nodeId": review["id"], "reason": "请预览发布条件和目标后确认运行"}}, nil
		}
	}
	src, err := q.controlSource(in, result)
	if err != nil {
		var issue *problem
		if in.defaults && errors.As(err, &issue) && issue.status == 400 && (issue.planIssue["code"] == "ARTIFACT" || issue.planIssue["code"] == "INPUT") {
			return &controlRunPlan{confirm: object{"outcome": "NEEDS_CONFIRMATION", "version": in.version, "nodeId": start["id"], "reason": issue.message}}, nil
		}
		return nil, err
	}
	if src.scene != nil && src.scene.environment != nil {
		if src.platform {
			return nil, reject(400, "环境角色仅支持需要执行服务器的入口")
		}
		fixed = []string{src.scene.server}
	}
	if src.platform {
		return src.plan(in, nil, commit)
	}
	target, err := q.controlRunTarget(in, start, fixed, commit)
	if err != nil {
		return nil, err
	}
	if err = q.graphArtifactInputs(in, src, []string{field(target, "id")}); err != nil {
		return nil, err
	}
	return src.plan(in, target, commit)
}

// Resolve shared inputs once per transaction. All members of a batch must see
// the same publication, project variables and workspace policy. The snapshot
// is immutable and does not hold a database transaction during streaming.
type controlRunSource struct {
	scene         *sceneSelection
	resources     object
	platform      bool
	git           []object
	files         *graphFilePlan
	graphID, slug string
	flow, env     object
	entries       []any
	root          any
	hasRunner     bool
	artifacts     *graphPathPlan
	history       object
}

func platformEntry(flow object, in graphStart) bool {
	return !flowsteps.Needs(flow).Server && len(items(in.inputs["serverIds"])) == 0
}

func (q *request) controlSource(in graphStart, publication *controlRunPlan) (*controlRunSource, error) {
	flow := publication.flow
	if err := q.workspaceEntry(in.project, flow); err != nil {
		return nil, err
	}
	nodes := items(flow["nodes"])
	config := obj(findObject(nodes, "type", "START")["start"])
	end := obj(findObject(nodes, "type", "END")["finish"])
	if at(config, "execution", "location") == "MANAGER" || at(config, "execution", "groupId") != nil {
		return nil, reject(400, "请按服务器预览已配置的执行目标")
	}
	for _, n := range nodes {
		for _, kind := range []string{"condition", "switch", "branch"} {
			if f := at(n, kind, "targetFact"); f != nil && (flow["model"] != "FLOW_V2" || f != "OS" && f != "PACKAGE_MANAGER" || at(n, kind, "parameterKey") != nil || at(n, kind, "key") != nil || at(n, "type") != "CONDITION" && at(n, "type") != "SWITCH") {
				return nil, reject(400, "系统信息条件只能选择系统或软件包管理器作为比较来源")
			}
		}
	}
	if config != nil && !known(config, "environmentRoleId", "allowedSources", "execution", "environmentSetId", "environmentEntries", "variables", "workspaceRebuild", "sources", "artifacts", "release", "dotenv", "deployment", "scheduling", "parameters") ||
		end != nil && !known(end, "workspaceRetention", "artifacts") {
		return nil, controlRunUnavailable()
	}
	var slug string
	if err := q.row("select slug from projects where id=? and deleted_at is null", in.project).Scan(&slug); err != nil {
		return nil, err
	}
	files, err := requestedGraphFiles(in, config)
	if err != nil {
		return nil, err
	}
	env, entries, err := q.graphEnvironmentLayers(in.project, slug, config, files)
	if err != nil {
		return nil, err
	}
	if failure, err := q.projectReadValues(in.project, flow, env); err != nil {
		return nil, err
	} else if failure != nil {
		return nil, graphCandidateRejected(failure)
	}
	if err := resolveRunParameters(in, config, env); err != nil {
		return nil, err
	}
	if in.triggerType != "" && len(obj(env["secretVariables"])) > 0 {
		return nil, reject(400, "自动执行不能使用敏感变量")
	}
	in.scene, err = q.sceneForFlow(in, flow)
	if err != nil {
		return nil, err
	}
	in.callEnvironment = env
	if findObject(nodes, "type", "FLOW_CALL") != nil {
		in.callHosts = append(slices.Clone(in.callHosts), frozenServerIDs(flow, nil)...)
		for _, id := range items(in.inputs["serverIds"]) {
			if server, ok := id.(string); ok {
				in.callHosts = append(in.callHosts, server)
			}
		}
		if in.scene != nil && in.scene.server != "" {
			in.callHosts = append(in.callHosts, in.scene.server)
		}
	}
	pins, e := q.flowResourcePins(in, flow, false)
	if e != nil {
		return nil, e
	}
	if platformEntry(flow, in) {
		for key := range obj(in.inputs["parameters"]) {
			if !strings.HasPrefix(key, "input:") {
				return nil, reject(400, "平台入口不接受工作区或产物参数")
			}
		}
		if in.inputs["dependencyCache"] != nil || files != nil {
			return nil, reject(400, "平台入口不使用构建缓存或仓库文件")
		}
		if err := ensureInputSources(env); err != nil {
			return nil, err
		}
		return &controlRunSource{scene: in.scene, resources: pins, platform: true, graphID: publication.graphID, slug: slug, flow: flow, env: env, entries: entries}, nil
	}
	if !q.api.Plan.Has("servers") {
		return nil, reject(400, "此入口需要服务器接入模块")
	}
	settings, _, _, err := q.operationDefaults(selectedHosts{ProjectIDs: []string{in.project}})
	if err != nil {
		return nil, err
	}
	if err := q.bindGraphService(in.project, config, env); err != nil {
		return nil, err
	}
	history, err := q.graphWorkspacePlan(in, flow)
	if err != nil {
		return nil, err
	}
	var git []object
	if history == nil || files != nil {
		git, err = q.graphGitBindings(in.project, flow, history, files)
		if err != nil {
			return nil, err
		}
	}
	artifacts, err := q.graphPathBindings(in, flow, config, end, env)
	if err != nil {
		return nil, err
	}
	return &controlRunSource{scene: in.scene, resources: pins, files: files, history: history, git: git, artifacts: artifacts, graphID: publication.graphID, slug: slug, flow: flow, env: env, entries: entries, root: settings["targetWorkspaceRoot"], hasRunner: q.api.GraphRunner != nil}, nil
}

func (src *controlRunSource) plan(in graphStart, target object, commit bool) (*controlRunPlan, error) {
	flow, env, entries := src.flow, src.env, src.entries
	nodes := items(flow["nodes"])
	config := obj(findObject(nodes, "type", "START")["start"])
	end := obj(findObject(nodes, "type", "END")["finish"])
	if src.platform {
		if target != nil {
			return nil, reject(400, "平台入口不接受批量服务器")
		}
		plan := object{"placement": object{"location": "PLATFORM"}, "environment": env, "finish": object{}}
		if config["scheduling"] != nil {
			plan["scheduling"] = config["scheduling"]
		}
		if entries != nil {
			plan["environmentEntries"] = entries
		}
		return src.freeze(in, plan, nil, env, entries, commit)
	}
	server := field(target, "id")
	finish := object{"workspaceRetention": firstValue(end["workspaceRetention"], "KEEP_ON_FAILURE")}
	if end["artifacts"] != nil {
		finish["artifacts"], finish["pathArtifactDefinitionIds"], finish["images"] = []any{}, []any{}, []any{}
	}
	plan := object{
		"placement":      object{"location": "TARGET", "target": target, "root": src.root, "projectSlug": src.slug},
		"buildSelection": object{"serverIds": []any{server}, "groupIds": []any{}, "strategy": "PARALLEL", "maxParallel": 1, "failurePolicy": "CONTINUE"},
		"sources":        []any{}, "environment": env, "finish": finish,
	}
	sources, err := src.gitSources(in, target)
	if err != nil {
		return nil, err
	}
	env, entries, err = src.files.bind(plan, env, entries, in.gitPins[server])
	if err != nil {
		return nil, err
	}
	if err := ensureInputSources(env); err != nil {
		return nil, err
	}
	if src.history != nil {
		sources = []any{}
	}
	plan["sources"] = sources
	if config["scheduling"] != nil {
		plan["scheduling"] = config["scheduling"]
	}
	if config["deployment"] != nil {
		plan["deployment"] = config["deployment"]
	}
	if service := at(config, "release", "serviceId"); service != nil {
		plan["serviceId"] = service
	}
	if src.history != nil {
		if src.history["serverId"] == target["id"] && src.history["hostKeyFingerprint"] != target["hostKeyFingerprint"] {
			return nil, reject(409, "历史工作区与当前执行服务器身份不匹配")
		}
		plan["workspaceSource"] = src.history
	}
	if in.gitValidation && len(sources) > 0 {
		plan["sourceValidationOnly"] = true
	}
	if entries != nil {
		plan["environmentEntries"] = entries
	}
	if config["artifacts"] != nil {
		plan["artifactInputs"] = []any{}
	}
	if err := src.artifacts.bind(plan, target, end); err != nil {
		return nil, err
	}
	if mode := field(in.inputs, "dependencyCache"); mode != "" {
		if !slices.ContainsFunc(nodes, func(n any) bool { return at(n, "build", "dependencyCache") != nil }) {
			return nil, reject(400, "当前入口未配置依赖缓存")
		}
		plan["dependencyCache"] = mode
	}
	return src.freeze(in, plan, target, env, entries, commit)
}

func (src *controlRunSource) freeze(in graphStart, plan, target, env object, entries []any, commit bool) (*controlRunPlan, error) {
	flow := src.flow
	nodes := items(flow["nodes"])
	server := field(target, "id")
	result := &controlRunPlan{graphID: src.graphID, flow: flow}
	inputs := object{"parameters": env["variables"]}
	if value, ok := in.inputs["value"].(string); ok {
		plan["value"] = redactLogText(value, nil)
		inputs["value"] = plan["value"]
	}
	for _, n := range nodes {
		if raw := at(n, "build", "dependencyCache"); raw != nil {
			if _, ok := depcache.Decode(raw); !ok || strings.TrimSpace(field(obj(at(n, "build")), "installCommand")) == "" {
				message := "请核对依赖工具、锁文件相对路径、版本、容量和安装命令"
				return nil, &problem{status: 400, message: message, planIssue: object{"code": "CONFIGURATION", "flowId": in.flowID, "nodeId": at(n, "id"), "fieldId": "dependencyCache", "message": message}}
			}
		}
		for _, kind := range []string{"condition", "branch", "switch"} {
			if key := field(obj(at(n, kind)), "parameterKey"); entries != nil && key != "" && at(env, "variables", key) == nil {
				message := fmt.Sprintf("条件变量「%s」需要由环境变量列表提供普通值", key)
				return nil, &problem{status: 400, message: message, planIssue: object{"code": "CONFIGURATION", "flowId": in.flowID, "nodeId": at(n, "id"), "nodeName": at(n, "name"), "message": message}}
			}
		}
	}
	if src.scene != nil {
		if src.scene.environment != nil && server != src.scene.server {
			return nil, reject(403, "实际服务器与场景绑定不一致")
		}
		plan["scene"] = src.scene.summary()
		inputs["sceneId"] = src.scene.pin.ID
	}
	if len(src.resources) > 0 {
		plan["resources"] = src.resources
	}
	snapshot := object{"inputs": inputs, "environmentSet": env["environmentSet"], "checkoutProvenance": object{}, "parameterSources": object{}, "credentials": object{}, "simplified": plan, "deliveries": object{}, "children": object{}}
	if err := graphadvance.BindCommands(flow, snapshot); err != nil || plan["commandDigest"] != nil && !src.hasRunner {
		return nil, controlRunUnavailable()
	}
	selection, missing, err := selectWithTargetFacts(in, flow, target, snapshot)
	if err != nil {
		return nil, err
	}
	if commit && missing != "" {
		message := "请先填写本次运行的判断条件值"
		if in.defaults {
			return &controlRunPlan{confirm: object{"outcome": "NEEDS_CONFIRMATION", "version": in.version, "nodeId": missing, "reason": message}}, nil
		}
		return nil, &problem{status: 400, message: message, planIssue: object{"code": "INPUT", "nodeId": missing, "flowId": in.flowID, "parameterId": "conditionValue", "message": message}}
	}
	result.server, result.selection, result.snapshot = server, selection, snapshot
	result.digest = graphRunDigest([]any{result.graphID, in.version, in.flowID, plan})
	if !commit {
		result.preview = result.previewData(in)
	}
	return result, nil
}

// Resolve the same remote identity for preview and submission.
func (q *request) controlRunTarget(in graphStart, start object, fixed []string, commit bool) (object, error) {
	issue := func(message string) error {
		return &problem{status: 400, message: message, planIssue: object{"code": "BUILD_TARGET", "fieldId": "start.execution.serverId", "flowId": in.flowID, "nodeId": start["id"], "nodeName": start["name"], "message": message}}
	}
	if len(fixed) > 1 {
		return nil, issue("请按服务器预览已配置的执行目标")
	}
	server := ""
	if len(fixed) == 1 {
		server = fixed[0]
	}
	if in.inputs["serverIds"] != nil {
		ids := items(in.inputs["serverIds"])
		if len(ids) != 1 || server != "" && ids[0] != server {
			return nil, issue("请从可用的执行服务器中选择本次目标")
		}
		server = ids[0].(string)
	}
	if server == "" {
		return nil, issue("请从可用的执行服务器中选择本次目标")
	}
	if commit {
		if _, err := q.exec("update servers set id=id where id=?", server); err != nil {
			return nil, err
		}
	}
	targets, err := q.graphTargets([]string{server})
	if err != nil {
		var p *problem
		if errors.As(err, &p) && p.status == 400 {
			return nil, issue(p.message)
		}
		return nil, err
	}
	return parseObject(encode(targets[0]))
}

func (p *controlRunPlan) previewData(in graphStart) object {
	plan := obj(p.snapshot["simplified"])
	target := obj(at(plan, "placement", "target"))
	simple := selectFields(plan, "scene", "resources", "targetFacts", "dotenv", "environmentEntries", "finish", "artifactInputs", "pathArtifacts", "serviceId", "deployment", "scheduling")
	if args := at(plan, "environment", "runtimeInputs"); args != nil {
		simple["runtimeInputs"] = args
	}
	sources, checkouts := graphGitPreview(plan, p.flow)
	simple["sources"] = sources
	publicGraphInputPaths(simple)
	if source := obj(plan["workspaceSource"]); source != nil {
		simple["workspaceSource"] = selectFields(source, "kind", "artifactId", "runId", "serverId", "createdAt", "sizeBytes", "sources")
	}
	simple["location"] = at(plan, "placement", "location")
	if target != nil {
		simple["serverId"], simple["serverName"] = target["id"], target["name"]
		simple["workspaceRetention"] = at(plan, "finish", "workspaceRetention")
	}
	scripts, gates := []object{}, []object{}
	var caches []object
	nodes := make([]object, 0, len(p.selection.Order))
	routes := make([]object, 0, len(items(p.flow["edges"])))
	conditional := map[string]int{}
	for i, v := range items(p.flow["edges"]) {
		edge := maps.Clone(obj(v))
		edge["status"] = "EXCLUDED"
		if slices.Contains(p.selection.Incoming[field(edge, "to")], i) && edge["when"] != nil {
			conditional[field(edge, "from")]++
		}
		routes = append(routes, edge)
	}
	certain := map[string]bool{p.selection.Order[0]: true}
	for _, id := range p.selection.Order {
		n := findObject(items(p.flow["nodes"]), "id", id)
		if raw := at(n, "build", "dependencyCache"); raw != nil {
			c, ok := depcache.Decode(raw)
			if ok {
				bucket := depcache.Bucket(in.project, field(target, "id"), in.flowID, id)
				caches = append(caches, object{"nodeId": id, "name": n["name"], "tool": c.Tool, "toolchain": c.Toolchain, "lockFile": c.Lock, "path": depcache.Directory + "/" + bucket[:12],
					"mode": firstValue(plan["dependencyCache"], "USE"), "usedBytes": depcache.Usage(taskLogDir(), bucket, now()), "maxMiB": c.MaxMiB, "expireDays": c.Days})
			}
		}
		if n["type"] == "SOURCE_REVIEW" || n["type"] == "CONFIRM" {
			gates = append(gates, object{"kind": n["type"], "nodeId": id, "flowId": in.flowID, "name": n["name"]})
		}
		if n["type"] == "SHELL" || n["type"] == "CHECK" || n["type"] == "BUILD" {
			scripts = append(scripts, object{"flowId": in.flowID, "nodeId": id, "nodeName": n["name"], "serverId": target["id"], "serverName": target["name"], "directory": firstValue(at(n, "shell", "directory"), at(n, "build", "repoPath"), ".")})
		}
		nodes = append(nodes, object{"nodeId": id, "name": n["name"], "type": n["type"], "selected": slices.Contains(p.selection.Selected, id), "conditional": len(items(n["reads"])) > 0})
		for _, i := range p.selection.Incoming[id] {
			edge := routes[i]
			from := field(edge, "from")
			edge["status"] = "POSSIBLE"
			if certain[from] && (edge["when"] == nil || conditional[from] == 1) {
				certain[id] = true
				edge["status"] = "CERTAIN"
			}
		}
	}
	var pending []object
	for _, raw := range items(p.flow["nodes"]) {
		n := obj(raw)
		if len(items(n["reads"])) > 0 && slices.Contains(p.selection.Selected, field(n, "id")) {
			pending = append(pending, selectFields(n, "id", "name", "reads"))
		}
	}
	if len(pending) > 0 {
		simple["pendingInputs"] = pending
	}
	if len(caches) > 0 {
		simple["dependencyCaches"] = caches
	}
	return object{"projectId": in.project, "graphId": p.graphID, "flowId": in.flowID, "flowName": p.flow["name"],
		"version": in.version, "configurationHash": p.digest, "environmentSet": p.snapshot["environmentSet"], "parameters": object{}, "parameterSources": object{},
		"routing": routes, "nodes": nodes, "deliveries": []any{}, "checkouts": checkouts, "scripts": scripts, "gates": gates,
		"executionPlan": object{"targets": []any{}, "settings": []any{}, "environmentFiles": []any{}, "variables": []any{}, "deferred": []any{}},
		"planSections":  object{"开始配置与交付": p.digest}, "simplified": simple}
}
