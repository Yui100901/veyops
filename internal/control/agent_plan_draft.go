package control

import (
	"regexp"
	"slices"
	"strings"
)

func (turn *chatTurn) operationPlanContext() bool {
	if turn.page["kind"] == "COMMAND_TARGETS" || turn.page["kind"] == "OPERATION_PLAN" {
		return true
	}
	text := strings.ToLower(turn.text)
	for _, term := range []string{"运维方案", "运维链", "运维命令", "operation plan", "巡检方案"} {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

// A proposed non-stopping step needs an explicit opt-in. An ambiguous
// instruction is never enough to change the default stop-on-error policy.
var planStop = regexp.MustCompile(`(?i)(不要|不应|不能|不允许|不准|无需|不得|禁止|别|不再|不).{0,10}(继续|continue)|(失败|遇错|出错)(后|就|即|时)?(停止|停|终止)|do not continue`)
var planContinue = regexp.MustCompile(`(?i)(失败|出错|遇错)(后|时)?(仍|也|依然|仍然)?(要|需)?继续|continue on failure|(按|设为|使用)\s*continue\b`)

func (turn *chatTurn) planContinueRequested() bool {
	return planContinue.MatchString(turn.text) && !planStop.MatchString(turn.text)
}

func (turn *chatTurn) planGuidance() string {
	text := strings.ToLower(turn.text)
	guide := " 用户明确要求新建或起草运维方案时直接用 suggest_operation_plan，即使简述也生成可复用草稿。推荐已有方案才填 operationPlanId。只读会话可起草，但不运行。只问现状时不要起草。未选服务器时省略 serverIds，不执行探测。每一步写合法 JSON 字符串，脚本用 POSIX sh 和 set -eu，尽量使用简单命令，避免多层引号、难以转义的正则和不支持的 pipefail。系统不一定使用 systemd。不要携带口令，不输出敏感变量。"
	install := strings.Contains(text, "安装") || strings.Contains(text, "初始化")
	if install {
		guide += " 默认把安装分为三个步骤，分别检查 id -u、发行版、包管理器和已有版本，按需幂等安装，再验证版本、配置语法及服务状态。安装前核对包来源，优先使用用户指定的发行版仓库。不要擅自添加外部源或重装已有组件。"
		if strings.Contains(text, "docker") && (strings.Contains(text, "debian") || strings.Contains(text, "ubuntu")) {
			guide += " Debian 或 Ubuntu 优先核对 APT 中 docker.io 与 Compose v2 软件包是否可用。"
		}
	}
	if !install && (strings.Contains(text, "巡检") || strings.Contains(text, "检查") || strings.Contains(text, "核对") || strings.Contains(text, "查磁盘")) {
		guide += " 只读巡检按职责拆分，遵守指定的顺序和步骤数。常规 Linux 巡检依次用 uname 与 uptime 查看系统及运行时间、df 和 free 查看容量和内存、systemctl --failed 及负载信息检查异常。检查主机时间时分别列出本地和 UTC 时间、时区与同步状态。相关的只读命令合并，避免为单个命令建一个步骤。构建工具版本检查可合成一步，按平台逐一确认版本控制、编译器、运行时及包管理器，例如 JVM、Go、Rust、Python 和 Node.js 工具链，缺失项只报告。"
	}
	if strings.Contains(text, "分支") || strings.Contains(text, "条件") || strings.Contains(text, "发行版") {
		guide += " 明确要求系统分支时用 condition 的 targetFact（OS 是小写发行版 ID，PACKAGE_MANAGER 是包管理器命令名），匹配项写 cases，其他情况写 fallback。系统自动汇合，再按顺序执行 steps。不要用脚本取代用户要求的原生分支，不自动忽略错误。"
	}
	if turn.planContinueRequested() {
		guide += " 用户要求某一步失败后继续时，只在该步骤填写 failurePolicy=CONTINUE，保留真实退出码。"
	}
	return guide
}

func planConditionSchema() object {
	command := func(match bool) object {
		fields := object{"name": object{"type": "string"}, "command": object{"type": "string"}}
		required := []string{"name", "command"}
		if match {
			fields["value"] = object{"type": "string", "pattern": planCase.String(), "description": "OS 使用小写发行版 ID。包管理器使用 apt-get、dnf、yum、zypper、apk 或 pacman。"}
			required = append(required, "value")
		}
		return object{"type": "object", "additionalProperties": false, "properties": fields, "required": required}
	}
	return object{"type": "object", "description": "可选，按目标主机的真实信息二选一或多选一。汇合后执行 steps。", "additionalProperties": false, "required": []string{"targetFact", "cases", "fallback"}, "properties": object{
		"targetFact": object{"type": "string", "enum": []string{"OS", "PACKAGE_MANAGER"}},
		"cases":      object{"type": "array", "items": command(true), "minItems": 1, "maxItems": 10},
		"fallback":   command(false),
	}}
}

func (g *agentFlow) planCondition(c object) error {
	invalid := draftInputHint("condition 需要 targetFact 为 OS 或 PACKAGE_MANAGER，1 到 10 个互异的 cases（value、name、command）和一个 fallback（name、command）。")
	fact := field(c, "targetFact")
	cases := items(c["cases"])
	if !known(c, "targetFact", "cases", "fallback") || fact != "OS" && fact != "PACKAGE_MANAGER" || len(cases) < 1 || len(cases) > 10 {
		return invalid
	}
	seen := map[string]bool{}
	for _, v := range cases {
		match := field(obj(v), "value")
		if !planCase.MatchString(match) || seen[match] {
			return draftInputHint("请给每条匹配路径提供不同的小写系统标识或包管理器命令名，默认路径只填 fallback。")
		}
		if fact == "PACKAGE_MANAGER" && !slices.Contains([]string{"apt-get", "dnf", "yum", "zypper", "apk", "pacman"}, match) {
			return draftInputHint("包管理器仅支持 apt-get、dnf、yum、zypper、apk 或 pacman，其他情况请走 fallback。")
		}
		seen[match] = true
	}
	return g.decision(fact, object{"targetFact": fact}, c, invalid)
}
