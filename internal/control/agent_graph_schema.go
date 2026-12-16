package control

// Keep the model interface declarative. Only the server can allocate node IDs,
// generate edges, choose the trigger owner or publish a version.
func agentGraphSchema() object { return agentGraphSchemaFor(true) }

func agentGraphSchemaFor(admin bool) object { return graphToolSchema(admin, false) }

func (turn *chatTurn) graphSchema() object {
	return graphToolSchema(turn.scope.Role == "ADMIN", draftScheduleCues(turn.text).tagEvent)
}

func graphToolSchema(admin, tags bool) object {
	text := object{"type": "string"}
	desc := func(v string) object { return object{"type": "string", "description": v} }
	enum := func(v ...string) object { return object{"type": "string", "enum": v} }
	fields := func(props object, required ...string) object {
		o := object{"type": "object", "additionalProperties": false, "properties": props}
		if len(required) > 0 {
			o["required"] = required
		}
		return o
	}
	list := func(item object, limit int, doc string) object {
		o := object{"type": "array", "items": item, "maxItems": limit}
		if doc != "" {
			o["description"] = doc
		}
		return o
	}
	ids := object{"type": "array", "uniqueItems": true, "items": text, "maxItems": 100}
	proposal := fields(object{
		"name": text, "slug": object{"type": "string", "pattern": resourceSlug.String()}, "serviceType": enum(agentServiceTypes...),
		"port": object{"type": "integer", "minimum": 1, "maximum": 65535}, "protocol": enum("http", "https"),
	}, "name", "slug", "serviceType")
	output := fields(object{"name": text, "slug": text, "kind": enum("DIRECTORY", "FILE", "DOCKER_IMAGE"), "relativePath": text, "source": enum("CURRENT", "RUN_PARAMETER")}, "name", "slug", "kind")
	ref := fields(object{"kind": enum("BRANCH", "TAG", "COMMIT"), "value": text}, "kind", "value")
	step := fields(object{"name": text, "kind": enum("BUILD", "SHELL", "CHECK"), "command": text, "directory": text, "dockerfilePath": text, "imageSlug": text}, "name", "kind")
	check := fields(object{"name": text, "command": text, "directory": text}, "name", "command")
	postChecks := list(check, 20, "部署命令完成后依次执行的独立 CHECK。每项填写 name、command，可用工作区相对路径 directory。")
	branch := fields(object{"name": text, "steps": list(step, 8, "")}, "name", "steps")
	route := fields(object{"name": text, "value": text, "command": text}, "name", "command")
	input := fields(object{"artifactDefinitionId": text, "source": enum("RUN_PARAMETER", "FIXED", "UPSTREAM", "CURRENT"), "artifactId": text}, "artifactDefinitionId", "source")
	deploy := desc("工作区内执行。用已选产物的 environmentVariable，新镜像 team/web-api 用 \"$VEYOPS_ARTIFACT_TEAM_WEB_API\"，服务用 \"$VEYOPS_SERVICE_RUNTIME_NAME\" 命名。未知参数必须检查，缺失即停。")
	props := object{
		"projectId": text, "name": text, "repositoryId": text, "ref": ref,
		"additionalSources": list(fields(object{"repositoryId": text, "ref": ref}, "repositoryId"), 19, "多仓时添加其余仓库，使用各自检出目录。"),
		"serviceId":         text, "newService": proposal, "serverIds": ids, "environmentSetIds": ids,
		"artifactIds":    list(text, 20, "本次产出的已有定义 ID。仅消费历史或上游产物时留空。"),
		"newArtifacts":   list(output, 20, "新定义默认登记本次产出。文件或目录必须填 relativePath。仅需历史选择器且定义缺失可填 source=RUN_PARAMETER，不产生历史版本。文件和目录路径从工作区起算，镜像 slug 为不含标签的仓库名且不填路径。"),
		"artifactInputs": list(input, 20, "引用已有定义。历史选择用 RUN_PARAMETER，指定具体版本用 FIXED 并传已查得的 artifactId，上游用 UPSTREAM。本次产物配 deployCommand 会自动引用。"),
		"installCommand": text, "buildCommand": text, "dockerfilePath": text, "imageSlug": desc("Dockerfile 对应的本次镜像标识。多镜像时每个构建都要指定。"),
		"sourceDotenv":     object{"type": "boolean", "description": "仅在明确要求加载主仓库根目录 .env 时设 true，使用原生变量文件，禁止输出内容或在命令中 source。"},
		"sourceReview":     object{"type": "boolean", "description": "检出后暂停供人工审核源码。"},
		"parallel":         list(branch, 8, "2 至 8 路原生并行，每路 steps 顺序执行，自动汇合。不要写 shell 后台任务。"),
		"condition":        fields(object{"parameterKey": text, "defaultValue": text, "cases": list(route, 10, "每项提供 value 和命令"), "fallback": route}, "parameterKey", "defaultValue", "cases", "fallback"),
		"steps":            list(step, 20, "顺序追加。BUILD 的 command 在首仓目录执行，dockerfilePath 相对该目录。SHELL、CHECK 在工作区执行。显式 directory 均相对工作区。"),
		"deployCommand":    deploy,
		"preBuildChecks":   list(check, 20, "在检出和源码审核后、第一项构建前执行的独立 CHECK。每项填写 name、command，可用工作区相对路径 directory。"),
		"postDeployChecks": postChecks,
	}
	var idsByRole []string
	for _, spec := range flowTemplateCatalog() {
		id := field(spec, "id")
		if admin || id != "FROM_UPSTREAM" && id != "BUILD_DISTRIBUTE" && id != "SPLIT_DEPLOY" {
			idsByRole = append(idsByRole, id)
		}
	}
	props["templateId"] = enum(idsByRole...)
	obj(props["templateId"])["description"] = "使用画布指定或与需求匹配的模板，填写对应参数及实际命令。没有适合模板时省略此项，保留原生步骤。"
	note := "一次生成待采用的原生执行图，不发布或运行。顺序为检出、源码审核、preBuildChecks、可选构建、并行或条件分支与汇合、steps、deployCommand、postDeployChecks、登记。简单链只填需要的字段。已有服务用 serviceId，新服务用 newService。勿引用未采用候选的资源 ID。服务器可不选。只部署时可不选仓库。分析过仓库省略 ref 自动固定提交。所有命令使用 /bin/sh -c、set -eu，不用 pipefail。禁止凭据。"
	if admin {
		rule := fields(object{
			"kind": enum("WEBHOOK", "CRON", "API", "UPSTREAM"), "name": text,
			"webhookProtocol": enum("GITEA", "SIGNED", "BEARER"), "repositoryId": text, "ref": desc("可省略。分支格式 refs/heads/main。"),
			"cron": text, "timeZone": text, "cronMode": enum("RUN", "POLL"), "buildOnFirstObservation": object{"type": "boolean"},
			"upstreamFlowId": text, "upstreamStatus": enum("SUCCESS", "FAILED", "ANY"),
		}, "kind", "name")
		if tags {
			obj(rule["properties"])["tagPattern"] = desc("仅标签推送 WEBHOOK。所有标签用 *，名称前缀后接一个 *，语义化版本用 SEMVER。省略 ref。")
		}
		props["triggers"] = list(rule, 8, "采用后创建为暂停。推送用 WEBHOOK，Gitea 指定 GITEA。定时或轮询用 CRON 和五段表达式，轮询填 POLL。源码触发跟踪已核对的分支，多仓指定 repositoryId。已有上游用 UPSTREAM 和 list_execution_flows(draft=true) 返回的 ID。仅有一个能提供全部 UPSTREAM 产物的入口时可省略 upstreamFlowId 自动匹配。手动运行不填。")
		if tags {
			obj(props["triggers"])["description"] = "标签推送用 WEBHOOK 和 tagPattern，多仓指定 repositoryId，不填 ref。采用后创建为暂停。"
		}
		props["downstream"] = list(fields(object{"name": text, "artifactSlugs": ids, "serverIds": ids, "serviceId": text, "deployCommand": text, "postDeployChecks": postChecks}, "name", "artifactSlugs", "deployCommand"), 6, "同时新建下游部署入口。各自自动绑定本次生产链的成功触发和所选产物标识，未指定服务沿用主服务。")
	}
	return object{"type": "function", "function": object{"name": draftGraphTool, "description": note, "parameters": fields(props, "projectId", "name")}}
}
