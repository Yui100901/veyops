package control

import (
	"regexp"
	"strconv"
	"strings"
)

// A short request can carry an exact output count or an explicit restriction
// on rebuilding. Only check unambiguous forms. These checks never create a
// resource or authorize a trigger on the strength of the user's text.
var (
	exactOutputs       = regexp.MustCompile(`(准备|产出|生成|登记|构建|交付|输出)(共|全部|好|出)?\s*([0-9]{1,2}|[一二三四五六七八九十两])\s*[份个种项]\s*(产物|制品)`)
	draftLocalBuild    = regexp.MustCompile(`触发构建|构建出|起草构建|先构建|不依赖上游|同一入口|同一条执行链`)
	consumeAfterBuild  = regexp.MustCompile(`(上游|构建).{0,16}(成功|完成).{0,18}(再|后|就).{0,20}(消费|部署|发布|分发)`)
	historicalArtifact = regexp.MustCompile(`历史(站点|应用|构建|发布|镜像)?(版本|制品|产物|镜像|归档|构建|部署|回滚)`)
	negativeHistory    = regexp.MustCompile(`(不要|不再|不允许|不需要|不|无需|禁止)(再)?(使用|选用|选择|选|从|用|引用|依赖)?(已有的?|项目的?)?历史` +
		`|(不要|无需|禁止|不用|不需要)(生成|创建)?(执行链|执行图|部署|回滚)`)
	otherHistory = regexp.MustCompile(`历史(部署|构建|发布)的?(日志|记录|状态)|仅查看|仅查询|(git|源码|代码|分支|提交)\s*历史` +
		`|上游|多条|多个入口|分别生成|保留历史|保存历史|清理历史|查看历史|查询历史|[两三二]条执行|二选一|举例|例如|本次构建|当前构建|仅构建|只构建|构建并部署|构建后部署|从历史.{0,12}(重新构建|重建)`)
)

// Infer a stricter consistency check only for an explicit request. Mixed
// versions remain a valid deployment choice in other drafts.
var commonBuild = regexp.MustCompile(`同一批|同批次|同一构建|同一次(历史)?构建|同一次运行|相同构建|相同批次`)
var optionalBuild = regexp.MustCompile(`(无需|不必|不要求|不需要|不限定|不限制|不强制|不必是|可以不)(来自|属于|是|为|选择|使用|保证)?\s*$`)

func sameHistoryRun(text string) bool {
	if !strings.Contains(text, "历史") && !strings.Contains(text, "回滚") {
		return false
	}
	m := commonBuild.FindStringIndex(text)
	return m != nil && !optionalBuild.MatchString(text[:m[0]])
}

func needsRuntimeService(text string) bool {
	lower := strings.ToLower(text)
	for _, target := range []string{"systemd", "compose", "kubernetes", "helm", "puma", "php-fpm", "pm2"} {
		if strings.Contains(lower, target) {
			return true
		}
	}
	return false
}

// Require a real input only for a single, explicit historical deployment.
// Inspecting a previous rollout, rebuilding or designing alternatives must
// not make a version selector mandatory for every candidate in the turn.
func requiresHistoryInput(text string) bool {
	if !strings.Contains(text, "历史") {
		return false
	}
	text = strings.ToLower(text)
	return (strings.Contains(text, "部署") || strings.Contains(text, "回滚") || strings.Contains(text, "发布到") || strings.Contains(text, "发布历史")) &&
		historicalArtifact.MatchString(text) && !negativeHistory.MatchString(text) && !otherHistory.MatchString(text)
}

func (a draftArtifacts) hasHistoryInput() bool {
	for _, input := range a.inputs {
		if input["source"] == "RUN_PARAMETER" || input["source"] == "FIXED" {
			return true
		}
	}
	return false
}

func checkDraftIntent(text string, args object, artifacts draftArtifacts) error {
	if text == "" {
		return nil
	}
	contains := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(text, w) {
				return true
			}
		}
		return false
	}
	// An explicit request to build several flows may describe the bundle
	// rather than this candidate. Never infer automatic actions from it.
	if contains("不要生成", "不需要生成", "无需生成", "多条", "多个入口", "两条执行链", "三条执行链", "分别生成", "至少", "最多", "不超过", "举例", "例如", "重建", "重新构建") {
		return nil
	}
	if contains("二选一", "二路条件") && !contains("不要二选一", "无需二选一", "不需要二选一") && len(items(at(args, "condition", "cases"))) != 1 {
		return draftInputHint("二选一只需要一个条件和一条默认路径。请只填写一个 cases 项，另一项写入 fallback。")
	}
	if groups := exactOutputs.FindAllStringSubmatch(text, -1); len(groups) == 1 {
		n, _ := strconv.Atoi(groups[0][3])
		if n == 0 {
			n = map[string]int{"一": 1, "二": 2, "两": 2, "三": 3, "四": 4, "五": 5, "六": 6, "七": 7, "八": 8, "九": 9, "十": 10}[groups[0][3]]
		}
		if n > 0 && n <= 20 && n != len(artifacts.outputs) {
			return draftInputHint("本次登记数量与用户明确指定的产物总数不符。请核对已有定义和输出路径，逐项补齐 artifactIds 或 newArtifacts 及对应构建步骤，不要用冗余产物凑数。")
		}
	}
	if contains("同时", "也要", "构建并", "构建和部署", "构建链", "生产链", "构建入口", "手动构建", "重新打包") {
		return nil
	}
	if len(items(args["downstream"])) > 0 {
		if consumeAfterBuild.MatchString(text) && contains("复用已有", "仅部署", "只部署") && !contains("创建上游", "新建上游", "扇出", "分别部署", "先构建") {
			return draftInputHint("复用上游构建后分发时只创建消费入口。用 UPSTREAM 引用已登记的产物，多台目标用 serverIds。没有上游时请说明待绑定，不要另建生产入口或 downstream。")
		}
		return nil
	}
	if (contains("只构建", "仅构建", "仅打包", "只打包") || contains("为发布准备", "给发布准备", "发布准备") && exactOutputs.MatchString(text)) && args["deployCommand"] != nil {
		return draftInputHint("只准备发布产物不包含部署。请保留构建与登记，去掉 deployCommand。")
	}
	if !contains("上游", "条件", "禁止并行", "无需并行", "不要并行") && contains("并行构建", "并行执行", "并行打包") && len(items(args["parallel"])) == 0 {
		return draftInputHint("用户要求并行步骤。请用 parallel 的独立分支，汇合后的步骤放在 steps 中。")
	}
	if args["deployCommand"] != nil && args["serviceId"] == nil && args["newService"] == nil && contains("必要资源", "配套资源", "创建服务", "新建服务") &&
		!contains("不建服务", "不要创建", "无需创建", "不需要创建", "禁止创建", "不创建", "无需服务", "不关联", "不新增", "不新建", "只用现有", "仅用现有", "不要新建", "无需新建", "不用创建", "不必创建", "不需要服务") &&
		needsRuntimeService(text) {
		return draftInputHint("请核对应用部署入口的服务。用已登记的 serviceId，用户要求配套资源而服务不存在时提议 newService。只有发布文件或明确不需要服务时才省略。")
	}
	if consumeAfterBuild.MatchString(text) && contains("上游", "分发到", "自动部署到") && !draftLocalBuild.MatchString(text) && (len(artifacts.outputs) > 0 || args["repositoryId"] != nil || len(artifacts.inputs) > 0) {
		for _, v := range artifacts.inputs {
			if v["source"] == "UPSTREAM" {
				return nil
			}
		}
		return draftInputHint("需要的是上游完成后的消费入口。请使用 artifactInputs 的 UPSTREAM 引用对应产物，不要重复构建。若未找到真实上游，先省略上游规则并提示待绑定。")
	}
	return nil
}

// A named tool in the original job is stronger evidence than the mere
// presence of a Dockerfile in a repository. This is only a one-turn review
// hint. Never copy an executable from user text into a command or system prompt.
var namedMigrationTool = regexp.MustCompile(`(?:\b([a-zA-Z][\w.+-]{0,47})[ \t]+外部工具|外部[ \t]+([a-zA-Z][\w.+-]{0,47})[ \t]+工具|外部工具[ \t]+([a-zA-Z][\w.+-]{0,47})\b)`)

var skipMigrationCall = regexp.MustCompile(`(只|仅)(检查|检测|验证|核验|查询|探测)|(不|不用|不要|无需|禁止|不再|不可)(调用|使用|保留|依赖)|替换掉|去掉|移除`)

func migrationTool(text string) string {
	if !strings.Contains(text, "迁移") || !strings.Contains(text, "外部") || skipMigrationCall.MatchString(text) {
		return ""
	}
	matches := namedMigrationTool.FindAllStringSubmatch(strings.ReplaceAll(text, "`", ""), 2)
	if len(matches) != 1 {
		return ""
	}
	return strings.Join(matches[0][1:], "")
}

// Recognize direct calls, not dependency probes. This is a consistency
// check on an unexecuted draft, not a shell validator or permission check.
func reviewToolCall(tool string, nodes []object) string {
	if tool == "" {
		return ""
	}
	call := regexp.MustCompile(`(?m)(?:^[ \t]*|&&[ \t]*|;[ \t]*)(?:(?:exec|command|sudo)[ \t]+)?(?:[./][^ \t;&|\n]*/)?` + regexp.QuoteMeta(tool) + `(?:[ \t]+([^ \t\r\n;&|]*))?(?:[ \t\r\n;&|]|$)`)
	for _, node := range nodes {
		build := obj(node["build"])
		for _, script := range []string{field(build, "installCommand"), field(build, "buildCommand"), field(obj(node["shell"]), "command")} {
			for _, m := range call.FindAllStringSubmatch(script, -1) {
				switch m[1] {
				case "--version", "-V", "-v", "version", "--help", "help", "-h":
					continue
				}
				return ""
			}
		}
	}
	return "未识别到用户点名的外部工具调用。command -v、版本探测不能代替原任务。核实后在独立一行调用原工具，缺少参数时先校验待填变量，禁止猜测参数。若用户仅要求检查则保持检查并说明。"
}
