package control

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
)

var planID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var planParam = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
var planCase = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,47}$`)
var planKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,96}$`)

func inRange(v any, min, max int, whole bool) bool {
	n, ok := v.(float64)
	return ok && n >= float64(min) && n <= float64(max) && (!whole || math.Trunc(n) == n)
}
func known(o object, keys ...string) bool {
	if o == nil {
		return false
	}
	for k := range o {
		if !slices.Contains(keys, k) {
			return false
		}
	}
	return true
}
func stringField(o object, k string, min, max int, optional bool) bool {
	v, ok := o[k]
	if !ok || v == nil {
		return optional
	}
	s, ok := v.(string)
	return ok && validText(s, min, max)
}
func validParam(p object, v any) bool {
	switch p["type"] {
	case "STRING":
		s, ok := v.(string)
		// Command parameters in the original API use JavaScript String.length.
		return ok && len(utf16.Encode([]rune(s))) <= 1024 && !strings.ContainsRune(s, 0) && (p["required"] != true || s != "")
	case "NUMBER":
		_, ok := v.(float64)
		return ok
	case "BOOLEAN":
		_, ok := v.(bool)
		return ok
	}
	return false
}
func validateParams(params []any) error {
	seen := map[string]bool{}
	for _, v := range params {
		p := obj(v)
		name := field(p, "name")
		if !known(p, "name", "type", "description", "defaultValue", "required") || !planParam.MatchString(name) || seen[name] || !slices.Contains([]string{"STRING", "NUMBER", "BOOLEAN"}, field(p, "type")) || !stringField(p, "description", 0, 200, true) {
			return reject(400, "方案参数定义无效")
		}
		if x, ok := p["required"]; ok && x != nil {
			if _, ok = x.(bool); !ok {
				return reject(400, "必填标记无效")
			}
		}
		if x, ok := p["defaultValue"]; ok && !validParam(p, x) {
			return reject(400, "参数 "+name+" 不符合定义")
		}
		seen[name] = true
	}
	return nil
}
func validateChain(c object) error {
	fail := func() error { return reject(400, "执行链节点、分支或连线无效") }
	nodes, edges := items(c["nodes"]), items(c["edges"])
	if !known(c, "nodes", "edges") || len(nodes) < 3 || len(nodes) > 82 || len(edges) < 2 || len(edges) > 160 {
		return fail()
	}
	by := map[string]object{}
	out := map[string][]object{}
	start := ""
	ends, commands := 0, 0
	for _, v := range nodes {
		n := obj(v)
		id := field(n, "id")
		if !known(n, "id", "type", "name", "x", "y", "command", "timeout", "failurePolicy", "fact") || !planID.MatchString(id) || by[id] != nil || !stringField(n, "name", 1, 120, false) || strings.TrimSpace(field(n, "name")) == "" || !inRange(n["x"], 0, 20000, false) || !inRange(n["y"], 0, 20000, false) || !stepOptions(n) || !stringField(n, "command", 1, 65536, true) {
			return fail()
		}
		by[id] = n
		if f := n["fact"]; f != nil && f != "OS" && f != "PACKAGE_MANAGER" {
			return fail()
		}
		switch n["type"] {
		case "START":
			if start != "" {
				return fail()
			}
			start = id
		case "END":
			ends++
		case "COMMAND":
			if strings.TrimSpace(field(n, "command")) == "" {
				return fail()
			}
			commands++
		case "CONDITION":
			if n["fact"] == nil {
				return fail()
			}
		default:
			return fail()
		}
	}
	if start == "" || ends == 0 || commands == 0 {
		return fail()
	}
	for _, v := range edges {
		e := obj(v)
		from, to := field(e, "from"), field(e, "to")
		n := by[from]
		if !known(e, "from", "to", "when") || n == nil || by[to] == nil || n["type"] == "END" || to == start {
			return fail()
		}
		if val, yes := e["when"]; yes {
			when, ok := val.(string)
			if !ok || n["type"] != "CONDITION" || !planCase.MatchString(when) || n["fact"] == "PACKAGE_MANAGER" && !slices.Contains([]string{"apt-get", "dnf", "yum", "zypper", "apk", "pacman"}, when) {
				return fail()
			}
		}
		if slices.ContainsFunc(out[from], func(prev object) bool { return prev["when"] == e["when"] }) {
			return fail()
		}
		out[from] = append(out[from], e)
	}
	for id, n := range by {
		links := out[id]
		switch n["type"] {
		case "END":
		case "CONDITION":
			if !slices.ContainsFunc(links, func(e object) bool { return e["when"] != nil }) {
				return fail()
			}
		default:
			if len(links) != 1 {
				return fail()
			}
		}
	}
	color := map[string]int{}
	var visit func(string) bool
	visit = func(id string) bool {
		if color[id] != 0 {
			return color[id] == 2
		}
		color[id] = 1
		for _, edge := range out[id] {
			if !visit(field(edge, "to")) {
				return false
			}
		}
		color[id] = 2
		return true
	}
	if !visit(start) || len(color) != len(by) {
		return fail()
	}
	return nil
}
func stepOptions(s object) bool {
	return (s["timeout"] == nil || inRange(s["timeout"], 1, 3600, true)) && (s["failurePolicy"] == nil || s["failurePolicy"] == "STOP" || s["failurePolicy"] == "CONTINUE")
}
func (q *request) planDefinition() (object, error) {
	o, e := q.body("name", "description", "category", "osRequirements", "entryStartId", "projectId", "steps", "preChecks", "postChecks", "parameters", "chain", "canvas")
	if e != nil {
		return nil, e
	}
	if !stringField(o, "name", 1, 120, false) || !stringField(o, "description", 0, 2000, true) || !stringField(o, "category", 0, 100, true) || !stringField(o, "osRequirements", 0, 200, true) {
		return nil, reject(400, "方案基本信息无效")
	}
	for _, k := range []string{"description", "osRequirements"} {
		o[k] = firstValue(o[k], "")
	}
	o["category"] = firstValue(o["category"], "CUSTOM")
	for k, maxN := range map[string]int{"steps": 50, "preChecks": 15, "postChecks": 15, "parameters": 32} {
		if o[k] == nil {
			o[k] = []any{}
			continue
		}
		a, ok := o[k].([]any)
		if !ok || len(a) > maxN || k == "steps" && len(a) == 0 {
			return nil, reject(400, "步骤或参数数量无效")
		}
		if k == "parameters" {
			if e := validateParams(a); e != nil {
				return nil, e
			}
			continue
		}
		for _, v := range a {
			s := obj(v)
			if !known(s, "name", "command", "timeout", "failurePolicy") || !stringField(s, "name", 1, 120, false) || !stringField(s, "command", 1, 65536, false) || !stepOptions(s) || k != "steps" && s["failurePolicy"] != nil {
				return nil, reject(400, "方案步骤无效")
			}
		}
	}
	hasSteps := len(items(o["steps"]))+len(items(o["preChecks"]))+len(items(o["postChecks"])) > 0
	if _, supplied := o["canvas"]; supplied {
		if obj(o["canvas"]) == nil || o["chain"] != nil || hasSteps {
			return nil, reject(400, "请选择一种运维方案定义")
		}
		if o["projectId"] != nil && !buildFilterID(field(o, "projectId")) {
			return nil, reject(400, "projectId must be a UUID")
		}
		// The published canvas uses the same compiler as project execution graphs.
		entry, err := compilePlanCanvas(o)
		if err != nil {
			return nil, err
		}
		o["entryStartId"] = entry
	} else if o["projectId"] != nil || o["entryStartId"] != nil {
		return nil, reject(400, "项目和开始节点只用于公共执行图")
	} else if o["chain"] != nil {
		if hasSteps {
			return nil, reject(400, "请选择一种运维方案定义")
		}
		if e = validateChain(obj(o["chain"])); e != nil {
			return nil, e
		}
	} else if len(items(o["steps"])) == 0 {
		return nil, reject(400, "运维方案缺少执行链")
	}
	return o, nil
}
func parameterExports(params []any, values object) (string, error) {
	resolved, err := resolvePlanValues(params, values)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, p := range params {
		name := field(obj(p), "name")
		fmt.Fprintf(&b, "export VEYOPS_PARAM_%s='%s'\n", name, strings.ReplaceAll(resolved[name], "'", "'\"'\"'"))
	}
	return b.String(), nil
}

func resolvePlanValues(params []any, values object) (map[string]string, error) {
	resolved := map[string]string{}
	allowed := map[string]bool{}
	if e := validateParams(params); e != nil {
		return nil, e
	}
	for _, v := range params {
		p := obj(v)
		name := field(p, "name")
		allowed[name] = true
		x, ok := values[name]
		if !ok {
			x, ok = p["defaultValue"]
		}
		if !ok {
			if p["required"] == true {
				return nil, reject(400, "缺少必填参数 "+name)
			}
		} else if !validParam(p, x) {
			return nil, reject(400, "参数 "+name+" 不符合定义")
		}
		resolved[name] = valueText(x)
	}
	for k := range values {
		if !allowed[k] {
			return nil, reject(400, "提交包含未定义参数")
		}
	}
	return resolved, nil
}
