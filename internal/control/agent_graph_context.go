package control

import "strings"

// Attach drafting guidance only to relevant conversations. Keep ordinary
// resource questions and command approvals independent of draft generation.
func (turn *chatTurn) draftingGuidance() string {
	if turn.scope.Role == "VIEWER" {
		return ""
	}
	lower := strings.ToLower(draftSingleDeploy.ReplaceAllString(turn.text, "部署"))
	mentions := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(lower, w) {
				return true
			}
		}
		return false
	}
	if turn.operationPlanContext() {
		return turn.planGuidance()
	}
	if !mentions("执行图", "执行链", "执行流", "流水线", "部署", "发布", "迁移", "构建", "回滚", "草稿", "触发", "pipeline", "deploy", "workflow", "jenkins") {
		return ""
	}
	result := `
definition.requirements 按实际绑定列出用户的明确条件。MISSING 是漏项，PENDING 需要确认，UNVERIFIED 仍待验证。逐项说明缺口，不得把未核实的行为称为已完成。项目线索、模板默认值和建议均不能代替用户授权。
用户明确要生成、迁移或起草时，即使描述简短，也要用 draft_execution_graph 生成可审阅的原生候选。未要求生成、只问可行性、禁止创建或有循环依赖时只分析。用户禁止执行或发布仍可按其要求起草。不得执行命令来探索，不得尝试实际操作。
已有 projectId 直接用 list_project_resources 一次获取仓库、服务、产物，不必 list_projects 或 get_project。独立查询在同轮并发发起，尽量三轮内提交候选。按需查服务器或上游。构建时用 advise_project 核对选定仓库的清单与目标分支。用户的操作要求优先于清单的技术线索。明确指定服务器时用 list_servers 核对目标。用户明确指定分支时，advise_project 要传 branch，别用其他分支代替。优先复用匹配的服务和产物，不能把服务、产物定义、版本、运行的 ID 混用。没有指定服务器时留给运行时选择。缺少端口、外部路径等参数时用带引号的环境变量并在命令开头校验，缺失就停止，在回复里说明。不得编造实际资源或用空命令充数。
区分生产、消费与部署。“为发布准备产物”、打包、只构建都只登记实际输出，勿添加部署。同一个构建阶段的相关操作写入同一个 buildCommand，打包用 BUILD，不要改成脚本节点。未要求额外节点时，部署和验证放在同一段 deployCommand。构建结果的文件路径和数量须逐项核对。只部署或回滚要用 artifactInputs 与对应环境变量，不默认检出重建。历史默认 RUN_PARAMETER，指定真实版本才用 FIXED。并行用 parallel，条件用 condition，校验用 CHECK。按实际需要分开构建与部署，不为简单任务附加额外节点。构建目录默认在首仓内，其他仓库的 BUILD 要给出各自的 directory。产物路径、SHELL 与 CHECK 以及部署在工作区，使用 checkoutDirectory 和 relativePath 逐一核对。仅编译和打包时不创建运行服务，启动进程时关联或按需创建服务。用所选语言的依赖锁和构建工具，保留用户要求的各阶段。`
	if turn.scope.Role == "ADMIN" {
		result += `
用户明确要求自动触发或迁移原有触发方式时把规则写入 triggers，不要只写在文字里。即使用户禁止执行、配置外部系统或声称已启用，也可以按要求在草稿中保留暂停规则，最后明确说明尚未生效。不要把用户未要求的自动触发加进草稿。推送用 WEBHOOK，轮询用 CRON 与 POLL，定时用 CRON 与 RUN。时间未明确可提议保守周期并标明待确认，规则自动保存为暂停。盘点或补齐触发时先用 list_execution_flows(draft=false) 查当前发布版本。规则需区分启用、暂停和待授权；上下游不可见、未返回输入时不能推断缺失。仅为起草绑定上游时，再用 draft=true 查草稿生产入口及其输出。未找到时仍可起草仅消费 UPSTREAM 的部署链，清楚标注待绑定，不得虚构 ID。同时要求新建生产链和消费链时用主链登记产物及 downstream，在同一份候选内建立关联。手动运行不添加规则。`
	}
	cues := draftScheduleCues(turn.text)
	if cues.review {
		result += " " + cues.reviewNote()
		if cues.manual {
			result += " 用户没有给出具体自动事件时，不要补造 Webhook 或定时规则。保留手动入口，明确列出仍需人工确认的环节。"
		}
	}
	if cues.tagEvent && turn.scope.Role == "ADMIN" {
		result += " 用户要求 Git 标签触发。绑定真实的项目仓库并检出，在 triggers 中写 kind=WEBHOOK 和 tagPattern。手动检出可沿用默认分支，触发时仅检出已核对的标签提交。省略规则的 ref，不能用分支推送替代。仅语义化版本写 SEMVER，限定名称开头或某个系列时用原前缀加一个 *，未限定时写 * 并说明范围为所有标签。采用后暂停，仍需人工确认回调。"
		if pattern := requestedTagPattern(turn.text); pattern != "" {
			result += " 本次限定 tagPattern=" + pattern + "。"
		}
	} else if cues.tagOnly {
		result += " 保留手动草稿，不要把 Git 标签改成分支触发。"
	} else if turn.scope.Role == "ADMIN" && !cues.manual {
		if hint := cues.missing(nil, true); hint != "" {
			result += " " + hint + " 若已分析触发分支请省略 ref，沿用已核对的分支。"
		}
	}
	if mentions("签名密钥", "签名证书", "签名文件", "口令变量", "密码变量", "私钥文件", "keystore", "signing key", "signing password") {
		result += ` 涉及签名等敏感输入时只读已有的环境变量。使用 test -n "$KEYSTORE_PASSWORD" || exit 1 这样的独立检查，文件另用 test -r 检查，缺失时停止。变量名以项目配置为准。避免带冒号的参数展开、赋值、默认值和把口令传到命令行，不打印内容，不写入草稿或文件。`
	}
	if mentions("双仓", "多仓", "两个仓库", "分别构建", "多个仓库", "multi-repo") {
		result += " 需要从多个仓库构建时逐仓确认清单。在各自目录给出可验证的编译步骤，测试不能替代编译。例如 Go 项目按入口执行 go test 和 go build，前端按锁文件安装并执行已确认的构建脚本。若明确只在 Dockerfile 中编译则不重复。无依赖的仓库可用 parallel，所有分支汇合成功后再组合发布。"
	}
	if turn.needsBuildHints() {
		if mentions("rails", "puma") {
			result += " Rails 项目按 Gemfile.lock 用 Bundler 检查或安装依赖。若交付静态资源，请核对项目任务后运行 bundle exec rails assets:precompile。使用 Puma 时要核对 Puma 及其配置，按指定方式管理进程。不要猜测 unit 名或自动迁移数据库。"
		}
		if mentions("laravel", "php-fpm") {
			result += " 通过 Composer 按锁文件安装 PHP 依赖。Laravel 用 php artisan 核对框架和必要的缓存步骤，部署时按要求验证 PHP-FPM 与 Web 服务器。不要擅自修改数据库或生产配置。"
		}
		if mentions("rust", "cargo") && mentions("二进制", "归档", "可执行文件") {
			result += " Rust 二进制归档从 Cargo 清单核对目标，测试并执行 cargo build --release，按实际 target/release 路径登记 FILE。若没有证据确认文件名就列为待核对项，别以容器部署代替归档。"
		}
	}
	if mentions("cmake") {
		result += " CMake 交付安装目录时，配置、构建和 ctest 成功后用 cmake --install 指向工作区独立目录（未指定时可用 stage），登记该目录。未要求部署时不创建服务。"
	}
	if requiresPreBuildCheck(turn.text) {
		result += " 用户要求先独立检查再构建。文件检查填 preBuildChecks 数组，每项填 name 和 command，在构建前运行。顶层 buildCommand 先于 steps，不能在 steps 中补前置检查。"
	}
	if requiresPostDeployCheck(turn.text) {
		result += " 用户明确要求独立后置检查。在同一入口用 deployCommand 执行部署，用 postDeployChecks 数组在部署后逐项检查，每项只填 name 和 command。steps 位于部署之前，不可放后置检查。"
	}
	if mentions("历史", "回滚") && mentions("整套", "全套", "前后端", "完整服务") {
		result += " 整套回滚须按产物的 serviceIds 清点服务关联项，包括部署清单、镜像以及配套构建目录。除非用户指定子集，整套所需的每一项都应作为独立历史输入，并在部署前逐项检查。无依据时不要虚构额外组件。"
	}
	if mentions("迁移", "jenkins", "外部", "脚本") {
		result += `
迁移任务时先识别原任务的实际操作。外部工具任务的主要动作是调用该工具，它本身可以负责构建部署。除非用户明确另有要求，不要再为它添加镜像、部署、服务或产物。用户点名的外部工具必须保留可执行的原工具调用，工具名是固定的，先用 command -v 检查该工具，再用原命令名直接调用，不能改成自定义可执行变量。未知必填参数用受检变量，逐个加引号传递，禁用 eval。外部脚本要实际调用脚本，脚本路径未知时校验 SCRIPT_PATH 的存在性与执行权限，在独立一行调用脚本，优先保留脚本自身的解释器；明确要求分发时须包含真正的传输与远端步骤，凭据走预设的安全引用。不要猜测远端主机或擅自增加跨机传输。不可把这些任务替换成常规构建、仅打印说明或擅加容器。只读日志任务只查询有限行并支持过滤。`
	}
	tool := migrationTool(turn.text)
	if tool != "" {
		result += `
用户点名了原任务的外部工具。以原工具调用为主，不能只做依赖检查或版本探测。原参数未提供时，在同一个 buildCommand 中先用 command -v 检查，缺少工具立即退出；用 : "${TOOL_ARG:?待填原工具参数}" 检查必填值，再在独立一行用原命令名和 "$TOOL_ARG" 实际调用。多个参数分开校验和传递，不拼字符串。不要探测未确认支持的选项。仓库里的 Dockerfile、框架和 Nginx 配置本身不是发布要求，不能据此为外部工具任务额外构建或部署。用户另有明确的容器启动或部署要求时才补对应步骤。`
	}
	deployHints := tool == "" || mentions("docker run", "docker build", "明确部署", "容器启动", "启动容器", "部署到", "构建镜像")
	dockerTarget := mentions("docker", "镜像", "容器", "compose") && !mentions("外部脚本", "日志查询")
	if deployHints && dockerTarget && (tool != "" || !mentions("外部工具")) {
		result += `
若 Docker 是应用部署目标，应完成必要的语言测试与构建，选择正确的 Dockerfile，登记 DOCKER_IMAGE 并关联服务。如果只要镜像制品或构建，不创建服务、不启动容器。实际启动显式使用该产物变量和服务运行名，检查旧实例、保留已有端口映射、挂载、网络及配置依赖，验证运行状态。仅运行已有镜像时不要自行构建。历史或上游的 Compose 部署应消费同批次的清单和各镜像，不重新检出或构建，不能默认 latest。`
	}
	if deployHints && (needsRuntimeService(lower) || mentions("nginx")) {
		result += " 简短需求中的服务运行方式也是部署目标。用户要求生成配套资源且目标是上线应用时，在入口填写 serviceId，项目里没有匹配服务时用 newService 提议一个。保留指定进程管理方式，验证配置后才切换，完成后校验真实运行状态。Nginx 重载前验证 nginx -t，systemd 使用运行名并核对 systemctl is-active。Compose 先检查清单配置，运行后检查实际服务。用户仅要文件、制品或打包时不要自行部署。"
	}
	if mentions("并行", "并发构建", "parallel") {
		result += " 同一执行流并行任务必须写 parallel，每路先用 BUILD 命令创建所需目录和文件，再为该分支的镜像加一个独立的 Dockerfile BUILD。汇合后用 steps 的 CHECK 对照每项工作区相对路径验收，切勿只注册实际没有生成的目录。若只是提及已有的上游并行构建，本次只写消费链。"
	}
	if mentions("多路", "二选一", "按环境", "条件", "多环境", "按系统分支", "分支路由") {
		result += " 条件选择使用 condition。二选一只有一个 cases 项，另一条走 fallback，避免额外路径。不要擅自增加源码、服务和部署。cases 各自指定值，fallback 只填名称和命令。每路保留实际产出并在汇合后用 CHECK 校验。"
	}
	if mentions("历史", "回滚") {
		result += `
明确要求起草历史部署时，先区分产物定义和已构建的版本。未指定版本时，已有定义用 artifactInputs 的 RUN_PARAMETER。若还没有定义且用户允许创建关联资源，在同一个 draft_execution_graph 中用 newArtifacts 逐项声明 source=RUN_PARAMETER，必须写在每一项上。新定义不再填入 artifactInputs。文件给出相对路径，各镜像分别定义。没有版本、源码或服务器也能起草，保留运行时选择并说明未登记的版本不可部署。不可用 latest 替代，也不要为了寻找空项目里的版本反复查询。
用户指定版本或构建运行时，逐项按 artifactDefinitionId 加 artifactId 或 runId 查询，核实全部来源后才能用 FIXED。找不到指定版本时按用户要求停止，不可虚构、改用其他版本或声称已完成。仅查询历史时不要生成草稿。`
	}
	if requiresHistoryInput(lower) {
		result += " 提交草稿前同时核实服务关联和历史输入。产物路径由所选版本提供，不能要求手填路径、镜像标签或常规环境变量来代替版本选择。"
		if mentions("compose") {
			result += " Compose 历史部署至少核对并引用部署清单和对应的应用镜像。按实际服务逐项选择，不虚构组件数量。项目为空且允许创建时，可先提议清单 FILE 和应用 DOCKER_IMAGE，各自指定 source=RUN_PARAMETER，部署命令引用对应的 VEYOPS_ARTIFACT_ 变量。"
		}
	}
	if mentions("历史", "回滚", "上游", "只部署", "仅部署", "构建成功后") || consumeAfterBuild.MatchString(lower) {
		result += " 若任务是“上游成功后部署/分发”或“某台构建成功后将产物自动分发到多台”，当前入口只消费上游输出，不重建上游。目标多台是同一部署入口的 serverIds，不需要重建生产链。若上游不存在，切勿为补齐引用先生成一份生产候选，再用其临时 ID 起草消费链。优先复用已关联服务的匹配产物，整套交付时逐项选择同一发布所需的文件、各镜像及目录。消费多个产物时在命令中逐项检查输入变量。没有要求独立步骤时，部署前校验、部署和就绪检查可合为一段 deployCommand。明确一次创建多个入口才使用 downstream。"
	}
	if mentions("仅手动", "手动运行", "触发方式为手动") {
		result += " 仅手动时完全省略 triggers。"
	}
	return result
}

// Version metadata is opt-in. Never expose storage locations, server paths,
// payloads, credentials, variable values or the commands of other flows.
func (q *request) draftArtifactVersions(project string, args object) (any, error) {
	id := field(args, "artifactDefinitionId")
	if !agentPolicyID(id) {
		return nil, draftInputHint("版本查询需要已登记的 artifactDefinitionId。")
	}
	query := `select id as "artifactId",artifact_definition_id as "artifactDefinitionId",graph_run_id as "runId",created_at as "createdAt",verification_status as "verificationStatus" from artifacts
 where project_id=? and artifact_definition_id=? and lifecycle_state='ACTIVE' and temporary_root_id is null and pruned_at is null and archive_deleted_at is null`
	vals := []any{project, id}
	for _, kv := range [][2]string{{"runId", "graph_run_id"}, {"artifactId", "id"}} {
		if args[kv[0]] != nil {
			if !agentPolicyID(field(args, kv[0])) {
				return nil, draftInputHint("版本和运行标识必须为真实 UUID。")
			}
			query += " and " + kv[1] + "=?"
			vals = append(vals, args[kv[0]])
		}
	}
	rows, err := q.rows(query+" order by created_at desc,id desc limit 21", vals...)
	if err != nil {
		return nil, err
	}
	return object{"versions": rows[:min(20, len(rows))], "hasMore": len(rows) > 20}, nil
}

func agentFlowOutputs(flow object) []string {
	end := findObject(items(flow["nodes"]), "type", "END")
	outputs := []string{}
	for _, o := range items(at(end, "finish", "artifacts")) {
		outputs = append(outputs, field(obj(o), "artifactDefinitionId"))
	}
	return outputs
}

func (turn *chatTurn) draftFlowIndex(q *request, project string, scopes map[string]proposalScope) (any, error) {
	def, err := q.triggerDefinition(project, 0, true)
	if err != nil {
		return nil, err
	}
	resources := checkToolScope(scopes, "list_project_resources", project, nil, nil) == nil && checkToolScope(scopes, "get_project", project, nil, nil) == nil
	out := []object{}
	for _, raw := range items(def["flows"]) {
		flow := obj(raw)
		if flow["model"] != "FLOW_V2" || !turn.canReadFlowIndex(flow, project, scopes) {
			continue
		}
		entry := selectFields(flow, "id", "name")
		if resources {
			entry["artifactDefinitionIds"] = agentFlowOutputs(flow)
		}
		out = append(out, entry)
	}
	// Only END registrations are present. A deployment that consumes
	// upstream artifacts may legitimately have no output of its own.
	return object{
		"view":       "DRAFT_OUTPUTS",
		"note":       "仅显示草稿入口及可见的输出。输出为空不代表没有输入或触发器。请用 list_execution_flows(draft=false) 核对已发布的规则与输入，无法查询时说明尚未核实。",
		"draftFlows": out,
	}, nil
}
