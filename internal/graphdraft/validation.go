package graphdraft

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/Yui100901/veyops/internal/buildreport"
	"github.com/Yui100901/veyops/internal/depcache"
	"github.com/Yui100901/veyops/internal/gitcheckout"
)

// A strict compilation can report one configuration issue in each flow. Keep
// these distinct so the editor can take the user straight to the affected node.
type publicationFault []Object

func (f publicationFault) Error() string { return str(f[0], "message") }

// PublicationIssues converts validation errors to the wire diagnostics. Never
// call this on a database error, since the message is shown in the editor.
func PublicationIssues(err error) []Object {
	if err == nil {
		return []Object{}
	}
	var fault publicationFault
	if errors.As(err, &fault) {
		return fault
	}
	row := Object{"message": err.Error()}
	var issue *Issue
	if errors.As(err, &issue) {
		if issue.Flow != "" {
			row["flowId"] = issue.Flow
		}
		if issue.Node != "" {
			row["nodeId"] = issue.Node
		}
		if issue.Field != "" {
			row["fieldId"] = issue.Field
		}
		if issue.Edge != nil {
			row["edge"] = issue.Edge
		}
		if issue.Section != "" {
			row["fieldSection"] = issue.Section
		}
		if issue.Severity != "" {
			row["severity"] = issue.Severity
		}
	}
	return []Object{row}
}

func publicationMap(raw any) Object {
	v, _ := raw.(Object)
	return v
}

// CompilePublication expects a canvas already normalized by DraftFields. The
// interactive editor can save an incomplete action. A published graph cannot.
func CompilePublication(canvas Object) (Object, error) {
	definition, err := Compile(canvas, true)
	if err != nil {
		return nil, err
	}
	if err = ValidateReferences(definition); err != nil {
		return nil, err
	}
	var diagnostics publicationFault
	for _, raw := range list(definition, "flows") {
		flow := publicationMap(raw)
		if len(list(flow, "nodes")) > 100 || len(list(flow, "edges")) > 300 {
			return nil, &Issue{Message: fmt.Sprintf("执行流「%s」超过 100 个节点或 300 条连线的上限", str(flow, "name"))}
		}
		ordered := publicationOrder(flow)
		if len(ordered) != len(list(flow, "nodes")) || len(ordered) < 2 || ordered[len(ordered)-1]["type"] != "END" {
			return nil, &Issue{Flow: str(flow, "id"), Message: "执行流包含环、断开的节点或无法到达的结束节点"}
		}
		for _, node := range ordered {
			if message := invalidAction(node); message != "" {
				return nil, &Issue{Flow: str(flow, "id"), Node: str(node, "id"), Message: fmt.Sprintf("「%s」 → 「%s」 · %s", str(flow, "name"), str(node, "name"), message)}
			}
		}
		if issue := validateFlowActions(flow, ordered); issue != nil {
			diagnostics = append(diagnostics, issue)
		}
	}
	if len(diagnostics) > 0 {
		return nil, diagnostics
	}
	return definition, nil
}

// Compile preserves breadth-first node order in the snapshot. Validate in
// topological order, so a short branch cannot put END before another action.
func publicationOrder(flow Object) []Object {
	nodes := map[string]Object{}
	incoming := map[string]int{}
	out := map[string][]string{}
	for _, raw := range list(flow, "nodes") {
		n := publicationMap(raw)
		nodes[str(n, "id")] = n
	}
	for _, raw := range list(flow, "edges") {
		edge := publicationMap(raw)
		from, to := str(edge, "from"), str(edge, "to")
		out[from] = append(out[from], to)
		incoming[to]++
	}
	ordered := []Object{nodes[str(flow, "id")]}
	for i := 0; i < len(ordered); i++ {
		for _, to := range out[str(ordered[i], "id")] {
			incoming[to]--
			if incoming[to] == 0 {
				ordered = append(ordered, nodes[to])
			}
		}
	}
	return ordered
}

func secondsInRange(v any, limit int) bool {
	switch seconds := v.(type) {
	case float64:
		return seconds >= 1 && seconds <= float64(limit) && seconds == float64(int(seconds))
	case int:
		return seconds >= 1 && seconds <= limit
	default:
		return false
	}
}

// The draft DTO accepts a nullable comparison key. A publication can
// omit it for the default source, but may not specify an empty source.
func validComparisonKey(config Object) bool {
	key, given := config["key"]
	return !given || key == "input" || key == "commitSha"
}

// The original compiler applies JavaScript String.length after DTO checks.
func exceedsJSLength(value string, limit int) bool {
	return len(value) > limit && len(utf16.Encode([]rune(value))) > limit
}

func invalidAction(node Object) string {
	kind := str(node, "type")
	if !safeGraphID(str(node, "id")) {
		return "节点 ID 无效"
	}
	if kind == "FUNCTION" || node["operation"] != nil {
		return "功能节点须在画布中声明后编译"
	}
	for _, k := range []string{"condition", "branch", "switch"} {
		c := publicationMap(node[k])
		_, hasKey := c["key"]
		if fact := c["targetFact"]; fact != nil && (fact != "OS" && fact != "PACKAGE_MANAGER" || c["parameterKey"] != nil || hasKey) {
			return "系统信息条件只能选择一种比较来源"
		}
	}
	if branch := publicationMap(node["branch"]); branch != nil {
		cases := list(branch, "cases")
		if kind != "CONDITION" || node["condition"] != nil || len(cases) < 1 || len(cases) > 10 {
			return "条件分支须配置 1 到 10 个有效规则"
		}
		ids, values := map[string]bool{}, map[string]bool{}
		for _, raw := range cases {
			c := publicationMap(raw)
			id, value := str(c, "id"), str(c, "value")
			label := str(c, "label")
			if !safeGraphID(id) || c["value"] == nil || exceedsJSLength(value, 500) || exceedsJSLength(label, 100) || hasPlainCredential(value) || hasPlainCredential(label) {
				return "条件分支须配置 1 到 10 个有效规则"
			}
			if ids[id] || values[value] {
				return "条件分支的规则 ID 和匹配值须各自唯一"
			}
			ids[id], values[value] = true, true
		}
	}
	if kind == "SWITCH" {
		config := publicationMap(node["switch"])
		cases := list(config, "cases")
		if !validComparisonKey(config) || len(cases) < 1 || len(cases) > 10 {
			return "多分支节点须配置比较字段及 1 到 10 个匹配值"
		}
		seen := map[string]bool{}
		for _, raw := range cases {
			value, ok := raw.(string)
			if !ok || exceedsJSLength(value, 500) {
				return "多分支节点须配置比较字段及 1 到 10 个匹配值"
			}
			if config["key"] == "commitSha" {
				value = strings.ToLower(value)
				if !publicationSHA.MatchString(value) {
					return "按提交判断的分支必须填写完整提交 SHA"
				}
			}
			if seen[value] {
				return "多分支节点的匹配值不可重复"
			}
			if hasPlainCredential(value) {
				return "多分支匹配值只接受普通文本，请移除凭据"
			}
			seen[value] = true
		}
	} else if node["switch"] != nil {
		return "仅多分支节点可配置匹配值"
	}
	if kind == "DELAY" {
		if !secondsInRange(node["delaySeconds"], 86400) {
			return "延时节点须配置 1 到 86400 秒"
		}
	} else if node["delaySeconds"] != nil {
		return "仅延时节点可配置等待秒数"
	}
	if kind == "APPROVAL" || kind == "SOURCE_REVIEW" {
		if timeout := publicationMap(node["approval"])["timeoutSeconds"]; timeout != nil && !secondsInRange(timeout, 604800) {
			return "审批超时须在 1 到 604800 秒之间"
		}
	} else if node["approval"] != nil {
		return "仅审批节点可配置审批超时"
	}
	if kind != "CHECKOUT" && node["checkout"] != nil {
		return "仅源码拉取节点可配置仓库"
	}
	if kind == "SHELL" || kind == "CHECK" {
		if hasPlainCredential(str(publicationMap(node["shell"]), "command")) {
			return "Shell 命令包含明文凭据，请移除敏感值"
		}
	} else if node["shell"] != nil {
		return "仅 Shell 或检查节点可配置命令"
	}
	if node["build"] != nil && kind != "BUILD" || node["deploy"] != nil && kind != "DEPLOY_ARTIFACT" && kind != "ROLLBACK_ARTIFACT" || node["healthCheck"] != nil && kind != "HEALTH_CHECK" {
		return "功能配置与节点模块不匹配"
	}
	if kind == "LOG" {
		if strings.TrimSpace(str(node, "message")) == "" {
			return "请填写日志节点消息"
		}
		if hasPlainCredential(str(node, "message")) {
			return "日志消息包含明文凭据，请移除敏感值"
		}
	} else if node["message"] != nil {
		return "仅日志节点接受日志消息"
	}
	if node["flowId"] != nil && kind != "FLOW_CALL" {
		return "仅调用节点可引用其他执行流"
	}
	if kind == "CONDITION" && node["branch"] == nil {
		config := publicationMap(node["condition"])
		if _, ok := config["value"].(string); !ok || !validComparisonKey(config) {
			return "条件节点须配置比较字段与匹配值"
		}
		if hasPlainCredential(str(publicationMap(node["condition"]), "value")) {
			return "条件值应使用普通文本，不能包含明文凭据"
		}
	} else if node["condition"] != nil {
		return "仅条件节点可配置判断条件"
	}
	return ""
}

func executionDiagnostic(flow, node Object, field, message string) Object {
	return Object{"flowId": flow["id"], "nodeId": node["id"], "fieldId": field, "fieldSection": "execution", "severity": "ERROR", "message": "「" + str(node, "name") + "」 · " + message}
}

func validateFlowActions(flow Object, ordered []Object) Object {
	start := ordered[0]
	config := publicationMap(start["start"])
	report := func(id, msg string) Object { return executionDiagnostic(flow, start, id, msg) }
	if issue := validateFlowArtifacts(flow, ordered); issue != nil {
		return issue
	}
	sources := map[string]bool{}
	for _, raw := range list(config, "sources") {
		src := publicationMap(raw)
		id := str(src, "id")
		base := "start.sources." + id
		if sources[id] {
			return report(base, "源码标识不能重复")
		}
		sources[id] = true
		if str(src, "repositoryId") == "" {
			return report(base+".repositoryId", "请选择项目仓库")
		}
		if _, ok := gitcheckout.Modules(src); !ok {
			return report(base+".submodules", "请选择独立子仓并填写不重复的子模块路径")
		}
		if ref := publicationMap(src["ref"]); ref != nil && !publicationRef(ref) {
			return report(base+".ref", "请选择有效的分支、标签或完整提交 SHA")
		}
	}
	checkouts := 0
	for _, node := range ordered {
		shell, build := publicationMap(node["shell"]), publicationMap(node["build"])
		if build["dependencyCache"] != nil {
			if _, ok := depcache.Decode(build["dependencyCache"]); !ok || node["type"] != "BUILD" || strings.TrimSpace(str(build, "installCommand")) == "" {
				return executionDiagnostic(flow, node, "dependencyCache", "请填写安装命令、相对构建目录的依赖锁文件、工具链版本与缓存上限")
			}
		}
		if shell["reports"] != nil || build["reports"] != nil {
			reports := shell["reports"]
			valid := (node["type"] == "SHELL" || node["type"] == "CHECK") && build["reports"] == nil && shell["continueOnFailure"] != true && strings.TrimSpace(str(shell, "command")) != ""
			if node["type"] == "BUILD" {
				reports = build["reports"]
				valid = shell["reports"] == nil && strings.TrimSpace(str(build, "buildCommand")) != ""
			}
			if specs, ok := buildreport.Decode(reports); !valid || !ok || node["type"] == "BUILD" && !specs.Under(str(build, "repoPath")) {
				return executionDiagnostic(flow, node, "reports", "请为构建、检查或命令配置不同的工作区相对 XML 文件，构建报告需在构建目录下，每种格式限一份，不适用于忽略失败的步骤")
			}
		}
		if shell["retry"] != nil && (node["type"] != "CHECK" || shell["continueOnFailure"] == true || strings.TrimSpace(str(shell, "command")) == "") ||
			build["retry"] != nil && (node["type"] != "BUILD" || build["dockerfilePath"] != nil || strings.TrimSpace(str(build, "buildCommand")) == "") {
			return executionDiagnostic(flow, node, "retry", "仅允许重试已确认可安全重复的检查命令或普通构建命令")
		}
		if node["type"] != "CHECKOUT" {
			continue
		}
		if len(sources) == 0 {
			return report("start.sources", "请配置代码拉取使用的项目仓库")
		}
		checkouts++
		if checkouts > 1 {
			return executionDiagnostic(flow, node, "operation", "一次运行只需一个代码拉取动作，它会检出开始节点配置的仓库")
		}
	}
	if len(sources) > 0 && checkouts == 0 {
		return report("start.sources", "请添加代码拉取动作以检出配置的仓库")
	}
	declared, issue := publicationEnvironment(flow, start, sources)
	if issue != nil {
		return issue
	}
	execution := publicationMap(config["execution"])
	if execution["serverId"] != nil && execution["serverIds"] != nil {
		return report("start.execution.serverId", "请使用一组固定执行服务器")
	}
	if execution["serverIds"] != nil && len(list(execution, "serverIds")) == 0 {
		return report("start.execution.serverId", "请至少选择一台固定执行服务器")
	}
	for _, node := range ordered {
		fail := func(field, message string) Object { return executionDiagnostic(flow, node, field, message) }
		if !slices.Contains([]string{"START", "END", "CHECKOUT", "SHELL", "CHECK", "BUILD", "SOURCE_REVIEW", "LOG", "DELAY", "CONDITION", "SWITCH", "PARALLEL", "JOIN"}, str(node, "type")) {
			return fail("operation", "当前简化流程尚未支持此动作")
		}
		for _, k := range []string{"condition", "branch", "switch"} {
			if key := str(publicationMap(node[k]), "parameterKey"); key != "" && !declared[key] {
				return fail("parameterKey", "分支条件须选择开始节点的普通变量")
			}
		}
		switch node["type"] {
		case "BUILD":
			build := publicationMap(node["build"])
			if !publicationPath(str(build, "repoPath")) {
				return fail("build.repoPath", "请填写不含父级跳转的相对路径")
			}
			if file := str(build, "dockerfilePath"); file != "" {
				if !publicationPath(file) {
					return fail("build.dockerfilePath", "请填写不含父级跳转的相对路径")
				}
				if path.Clean(strings.TrimSpace(file)) == "." {
					return fail("build.dockerfilePath", "请选择构建目录下的 Dockerfile")
				}
			} else if strings.TrimSpace(str(build, "buildCommand")) == "" && strings.TrimSpace(str(build, "installCommand")) == "" {
				return fail("build.buildCommand", "请填写构建命令")
			}
		case "SHELL", "CHECK":
			shell := publicationMap(node["shell"])
			if !publicationPath(str(shell, "directory")) {
				return fail("shell.directory", "请填写不含父级跳转的相对路径")
			}
			if strings.TrimSpace(str(shell, "command")) == "" {
				return fail("shell.command", "请填写执行命令")
			}
		case "SOURCE_REVIEW":
			if len(sources) == 0 {
				return fail("operation", "源码审核需要开始节点的仓库")
			}
		}
	}
	return nil
}
