package graphdraft

import (
	"strings"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

func WaitProblem(n Object, deadline any) string {
	kind := str(n, "type")
	if kind != "CONFIRM" && n["confirmation"] != nil || kind != "ITERATE" && n["iteration"] != nil {
		return "控制配置与步骤类型不匹配"
	}
	if kind != "CONFIRM" && kind != "ITERATE" {
		return ""
	}
	if dtoGraphNode(n) != nil {
		return "确认或迭代的配置不完整或超出范围"
	}
	if kind == "CONFIRM" {
		c := publicationMap(n["confirmation"])
		if strings.TrimSpace(str(c, "prompt")) == "" || unsafeInput(str(c, "prompt")) || flowsteps.Sensitive(c["prompt"]) {
			return "请填写不含凭据的确认事项"
		}
		return ""
	}
	if !secondsInRange(deadline, 604800) {
		return "有界检查必须在开始节点设置整链超时（1 到 604800 秒）"
	}
	c := publicationMap(n["iteration"])
	if c == nil {
		return "请设置检查条件、次数上限及间隔"
	}
	if v := list(c, "items"); len(v) > 0 && float64(len(v)) != c["maxAttempts"] {
		return "使用列表时请将最大次数设为列表长度"
	}
	_, reason := flowsteps.Probe(c, nil)
	return reason
}
