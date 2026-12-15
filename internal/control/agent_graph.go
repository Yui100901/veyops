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

func agentGraphSchema() object {
	text := object{"type": "string"}
	ids := object{"type": "array", "uniqueItems": true, "items": text, "maxItems": 100}
	fields := func(props object, required ...string) object {
		return object{"type": "object", "additionalProperties": false, "properties": props, "required": required}
	}
	proposal := fields(object{
		"name": text, "slug": object{"type": "string", "pattern": resourceSlug.String()}, "serviceType": object{"type": "string", "enum": agentServiceTypes},
		"port": object{"type": "integer", "minimum": 1, "maximum": 65535}, "protocol": object{"type": "string", "enum": []string{"http", "https"}},
	}, "name", "slug", "serviceType")
	output := fields(object{"name": text, "slug": text, "kind": object{"type": "string", "enum": []string{"DIRECTORY", "FILE", "DOCKER_IMAGE"}}, "relativePath": text}, "name", "slug", "kind")
	return object{"type": "function", "function": object{
		"name": draftGraphTool,
		"description": "一次生成一条待采用的串行草稿，不发布或运行。先查询资源 ID。分析过仓库后省略 ref，系统锁定已分析的提交。服务器可不选。已有服务用 serviceId，新服务用 newService，不能同时填。构建命令、dockerfilePath 或 deployCommand 至少一个。构建在仓库子目录，部署在工作区。" +
			"未采用草稿中的新资源还未登记，不能在后续草稿中引用其 ID。需要上游产物时请说明缺项，不要改用本次产物。" +
			"所有命令均由 /bin/sh -c 执行。使用 POSIX sh 和 set -eu，避免依赖 pipefail，分步检查管道各阶段的退出状态。" +
			"文件和目录产物的 relativePath 相对工作区，包含仓库目录。DOCKER_IMAGE 使用不带标签的镜像仓库名作 slug，不填 relativePath。artifactIds 和 newArtifacts 均登记本次产物。不能创建触发器、并行分支或上游和历史产物引用。禁止凭据。",
		"parameters": fields(object{
			"projectId": text, "name": text, "repositoryId": text, "ref": fields(object{"kind": object{"type": "string", "enum": []string{"BRANCH", "TAG", "COMMIT"}}, "value": text}, "kind", "value"),
			"serviceId": text, "newService": proposal, "serverIds": ids, "environmentSetIds": ids,
			"artifactIds": ids, "newArtifacts": object{"type": "array", "maxItems": 20, "items": output},
			"installCommand": text, "buildCommand": text, "dockerfilePath": text,
			"deployCommand": object{
				"type": "string",
				"description": "部署本次构建时，引用已选产物的 environmentVariable。新产物的变量名为 VEYOPS_ARTIFACT_ 加 slug 大写，每段连续的非字母数字替换为一个下划线。" +
					"例如镜像 team/web-api 用 \"$VEYOPS_ARTIFACT_TEAM_WEB_API\"，不要改用 latest 或自行假定镜像变量。关联服务后用 \"$VEYOPS_SERVICE_RUNTIME_NAME\" 命名容器或 systemd 服务。未提供的参数须显式检查，缺失时停止。",
			},
		}, "projectId", "name"),
	}}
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
	project := field(args, "projectId")
	if !known(args, "projectId", "name", "repositoryId", "ref", "serviceId", "newService", "serverIds", "environmentSetIds", "artifactIds", "newArtifacts", "installCommand", "buildCommand", "dockerfilePath", "deployCommand") {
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
		v := field(args, k)
		if !stringField(args, k, 1, 65536, true) {
			return nil, draftInputHint(k + " 须为 1 到 65536 个字符的字符串，不使用时请省略。")
		}
		if privateCommandText.MatchString(v) || secretAssignment.MatchString(v) {
			return nil, draftInputHint(k + " 不能包含凭据或凭据赋值，请直接引用预先配置的环境变量。")
		}
		if k != "dockerfilePath" && startsWithPipefail(v) {
			return nil, draftInputHint("节点由 /bin/sh -c 执行，目标可能不支持 pipefail。请检查所有命令，改用 set -eu 并分步检查管道各阶段，确需 Bash 时先验证可用再显式调用。")
		}
	}
	servers, err := agentGraphIDs(args, "serverIds")
	if err != nil {
		return nil, draftInputHint("serverIds 仅可填写不重复的服务器 UUID 数组，未指定服务器时请省略。")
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
	binding := object{"serviceId": svc, "repositoryId": repo, "environmentSetIds": sets, "artifactIds": outputs, "serverIds": servers}
	// Normalize slices and numbers to the same types as persisted tool receipts.
	binding, err = parseObject(encode(binding))
	if err != nil {
		return nil, err
	}
	grant, err := q.agentGraphGrant(project, ownedConversation{page: turn.page, project: turn.project}, binding, scopes)
	if err == errUnregisteredBinding {
		return nil, draftInputHint("请用 list_project_resources 核对 serviceId、artifactIds 和 environmentSetIds。不能引用未采用草稿的新资源 ID。依赖尚未登记时保留已有候选并说明缺项。")
	}
	if err != nil {
		return nil, err
	}
	config := object{}
	if len(servers) > 0 {
		config["execution"] = object{"serverIds": servers}
	}
	if len(sets) > 0 {
		entries := []object{}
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
	if repo != "" {
		src := object{"id": "source", "repositoryId": repo}
		if args["ref"] != nil {
			src["ref"] = args["ref"]
		}
		sha := field(turn.page, "commitSha")
		if evidence, ok := turn.analyzed[repo]; ok {
			current, err := turn.repositoryGrant(q, object{"projectId": project, "repositoryId": repo, "commitSha": evidence.sha})
			if err != nil {
				return nil, err
			}
			if current.revision != evidence.revision {
				return nil, reject(409, "仓库或凭据已变化，请重新分析")
			}
			sha = evidence.sha
		}
		if sha != "" {
			if ref := obj(args["ref"]); args["ref"] != nil && (ref["kind"] != "COMMIT" || ref["value"] != sha) {
				return nil, draftInputHint("该仓库已锁定提交。省略 ref 即可沿用本轮分析的提交，不能再改用分支或标签。")
			}
			src["ref"] = object{"kind": "COMMIT", "value": sha}
		}
		config["sources"] = []object{src}
		add("CHECKOUT", "取得源码")
	}
	build := object{}
	for _, key := range []string{"installCommand", "buildCommand", "dockerfilePath"} {
		if args[key] != nil {
			build[key] = args[key]
		}
	}
	var buildID any
	if len(build) > 0 {
		if repo != "" {
			build["repoPath"] = grant.directory
		}
		n := add("BUILD", "构建")
		n["build"] = build
		buildID = n["id"]
	}
	if args["deployCommand"] != nil {
		add("SHELL", "部署命令")["shell"] = object{"command": args["deployCommand"]}
	} else if buildID == nil {
		return nil, draftInputHint("至少提供 installCommand、buildCommand、dockerfilePath 或 deployCommand 之一。")
	}
	proposed := []object{}
	for _, raw := range items(args["newArtifacts"]) {
		o := obj(raw)
		if !known(o, "name", "slug", "kind", "relativePath") {
			return nil, draftInputHint("newArtifacts 每项仅支持 name、slug、kind 和可选的 relativePath。")
		}
		spec, err := definitionFields(o)
		if err != nil {
			return nil, draftInputHint("请核对 newArtifacts 的 name、slug、kind。FILE 和 DIRECTORY 使用工作区相对路径，DOCKER_IMAGE 的 slug 为不带标签的镜像仓库名且必须省略 relativePath。")
		}
		if _, used := grant.slugs[spec.slug]; used {
			return nil, draftInputHint("newArtifacts 的 slug 与本次选择或新增的产物重复，请仅登记一次。")
		}
		id := uuid.NewString()
		entry := object{"id": id, "name": spec.name, "slug": spec.slug, "kind": spec.kind}
		if spec.relative != nil {
			entry["relativePath"] = spec.relative
		}
		grant.slugs[spec.slug], grant.kinds[id] = true, spec.kind
		proposed = append(proposed, entry)
		outputs = append(outputs, id)
	}
	def["proposedArtifacts"] = proposed
	registered, inputs := []object{}, []object{}
	for _, id := range outputs {
		record := object{"artifactDefinitionId": id}
		if grant.kinds[id] == "DOCKER_IMAGE" && build["dockerfilePath"] != nil {
			record["buildNodeId"] = buildID
		}
		registered = append(registered, record)
		if args["deployCommand"] != nil {
			inputs = append(inputs, object{"artifactDefinitionId": id, "source": "CURRENT"})
		}
	}
	config["artifacts"] = inputs
	end := add("END", "完成")
	end["finish"] = object{"workspaceRetention": "KEEP_ON_FAILURE", "artifacts": registered}
	canvas, err := graph.canvas()
	if err != nil {
		return nil, err
	}
	normalized, err := graphdraft.DraftFields(object{"canvas": canvas})
	if err != nil {
		return nil, graphIssue(err)
	}
	if _, err = graphdraft.CompilePublication(normalized); err != nil {
		return nil, draftInputHint("执行图未通过发布校验。请核对源码引用、构建命令、Dockerfile 路径与登记产物的对应关系。")
	}
	def["canvas"] = canvas
	return object{"type": "PROJECT_GRAPH", "projectId": project, "draftOnly": true, "serverIds": servers, "definition": def, "binding": binding, "resourceKey": grant.key}, nil
}
