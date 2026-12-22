package flowsteps

import (
	"slices"
	"unicode/utf8"
)

const MaxRounds = 20

func init() {
	c := base("flows", "CONFIRM", "人工确认", "CONFIRM")
	c.Permissions = append(c.Permissions, "flow.confirm")
	c.Effect = "DECISION"
	c.Recovery = "DECISION"
	c.Timeout = 604800
	c.Editor = "WAIT"
	c.Inputs = []Field{field("confirmation", "OBJECT")}
	c.Outputs = []Field{field("decision", "TEXT"), field("decidedAt", "NUMBER")}
	register(c)
	loop := base("flows", "ITERATE", "有界检查", "ITERATE")
	loop.Recovery = "WAKE_AT"
	loop.Timeout = 604800
	loop.Editor = "WAIT"
	loop.Inputs = []Field{field("iteration", "OBJECT")}
	loop.Outputs = []Field{field("matched", "BOOLEAN"), field("attempts", "NUMBER")}
	register(loop)
}
func Outlets(kind string) []string {
	switch kind {
	case "CONFIRM":
		return []string{"CASE:CONFIRM", "CASE:REJECT", "CASE:TIMEOUT", "CASE:CANCEL"}
	case "ITERATE":
		return []string{"CASE:MET", "CASE:EXHAUSTED"}
	}
	return nil
}
func CanConfirm(c Object, owner, actor, role string) bool {
	if actor == "" || role != "ADMIN" && (role != "OPERATOR" || c["role"] != "OPERATOR") || c["independent"] == true && owner == actor {
		return false
	}
	users := list(c, "userIds")
	return len(users) == 0 || slices.Contains(users, any(actor))
}

// Only side-effect-free providers may be re-entered. No command, action,
// approval, flow call or arbitrary graph fragment can be nested in a poll.
func Probe(c Object, has func(string) bool) (Step, string) {
	probe := obj(c["probe"])
	s, reason := Resolve(probe, has)
	if reason != "" {
		return Step{}, reason
	}
	if s.Effect != "NONE" || s.Pure == nil {
		return Step{}, "迭代只允许已注册的只读检查，不能再次派发任务或重试操作"
	}
	// A list supplies the scalar input once per round.
	check := probe
	if len(list(c, "items")) > 0 {
		check = Object{"settings": probe["settings"], "reads": []any{Object{"as": "value"}}}
	}
	if msg := s.CheckSettings(check, true); msg != "" {
		return Step{}, msg
	}
	settings := obj(probe["settings"])
	for _, v := range settings {
		if Sensitive(v) {
			return Step{}, "检查参数不能包含凭据"
		}
	}
	key := str(c, "key")
	f, ok := FieldByKey(s.Outputs, key)
	if !ok || f.Sensitive || !PublicKey(key) {
		return Step{}, "请选择可读取的普通输出"
	}
	if _, valid := Literal(f.Type, str(c, "value")); !valid || f.Type != "NUMBER" && !slices.Contains([]string{"EQ", "NE"}, str(c, "op")) {
		return Step{}, "请使用与输出类型一致的退出条件"
	}
	if values := list(c, "items"); len(values) > 0 {
		input, ok := FieldByKey(s.Inputs, "value")
		if !ok || settings["value"] != nil {
			return Step{}, "列表需要一个未绑定的标量输入"
		}
		for _, v := range values {
			if !Scalar(input.Type, v) || Sensitive(v) || utf8.RuneCountInString(asText(v)) > 500 {
				return Step{}, "迭代列表类型不匹配或包含敏感内容"
			}
		}
	}
	return s, ""
}
func asText(v any) string { s, _ := v.(string); return s }
