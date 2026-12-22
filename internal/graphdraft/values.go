package graphdraft

import (
	"maps"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

// Each compiled entry has its own ancestry. A sibling branch appearing first
// in the serialized list is not a data dependency. After convergence, skipped
// producers remain distinguishable from a real zero/false result.
func validateReads(flow Object, ordered []Object) Object {
	parents := map[string][]string{}
	for _, raw := range list(flow, "edges") {
		e := publicationMap(raw)
		to := str(e, "to")
		parents[to] = append(parents[to], str(e, "from"))
	}
	ancestors := map[string]map[string]bool{}
	steps := map[string]flowsteps.Step{}
	params := map[string]string{}
	for _, raw := range list(publicationMap(ordered[0]["start"]), "parameters") {
		p := publicationMap(raw)
		kind := str(p, "kind")
		if kind == "SELECT" {
			kind = "TEXT"
		}
		params[str(p, "key")] = kind
	}
	for _, n := range ordered {
		id := str(n, "id")
		a := map[string]bool{}
		for _, p := range parents[id] {
			a[p] = true
			maps.Copy(a, ancestors[p])
		}
		ancestors[id] = a
		step, _ := flowsteps.Resolve(n, nil)
		steps[id] = step
		if step.Editor == "SIGNAL" {
			src := str(publicationMap(n["resourceSignal"]), "queryId")
			if !a[src] || steps[src].Editor != "QUERY" {
				return executionDiagnostic(flow, n, "resourceSignal", "请选择当前入口上游的属性、指标或日志查询")
			}
		}
		fail := func(msg string) Object { return executionDiagnostic(flow, n, "reads", msg) }
		bindings := list(n, "reads")
		branch := publicationMap(n["branch"])
		if len(bindings) == 0 {
			for _, raw := range list(branch, "cases") {
				if publicationMap(raw)["op"] != nil {
					return fail("类型化比较需要绑定运行时值")
				}
			}
			continue
		}
		used := map[string]bool{}
		for _, raw := range bindings {
			r := publicationMap(raw)
			key, as, kind, source, missing := str(r, "key"), str(r, "as"), str(r, "type"), str(r, "from"), str(r, "onMissing")
			if !flowsteps.PublicKey(as) || reservedParameter(as) || used[as] || !flowsteps.PublicKey(key) || missing == "" {
				return fail("请使用唯一的普通变量名，不能覆盖平台字段或读取敏感字段")
			}
			used[as] = true
			if source != "STEP" && r["nodeId"] != nil {
				return fail("只有步骤输出需要选择来源节点")
			}
			var expected string
			switch source {
			case "STEP":
				producer := str(r, "nodeId")
				if !a[producer] {
					return fail("只能引用当前入口的上游节点，请先汇合并行分支")
				}
				f, ok := flowsteps.FieldByKey(steps[producer].Outputs, key)
				if !ok || f.Sensitive {
					return fail("来源步骤没有提供该普通输出")
				}
				expected = f.Type
			case "PARAMETER":
				expected = params[key]
			case "PROJECT":
				if !reservedParameter(key) {
					expected = "TEXT"
				}
			case "SYSTEM":
				if key == "VEYOPS_PROJECT_ID" || key == "VEYOPS_PROJECT_SLUG" {
					expected = "TEXT"
				}
			case "EVENT":
				expected = flowsteps.EventFields[key]
			}
			if expected == "" || expected != kind {
				return fail("引用不存在或字段类型与来源不匹配")
			}
			if missing == "ROUTE" && step.Type != "CONDITION" {
				return fail("只有条件节点可按质量分流")
			}
			switch step.Type {
			case "FLOW_CALL":
				if step.Editor != "OPERATION" || missing != "FAIL" || publicationMap(publicationMap(n["operationCall"])["parameters"])[as] != nil {
					return fail("项目操作映射须在缺测时停止，不能重复赋值")
				}
			case "RESOURCE_ACTION":
				if missing != "FAIL" || publicationMap(publicationMap(n["resourceAction"])["parameters"])[as] != nil {
					return fail("动作输入须在缺测时停止，不能重复赋值")
				}
			case "LOG", "END":
			case "CONDITION":
				if as != "value" || len(bindings) != 1 || branch == nil || branch["parameterKey"] != nil || branch["targetFact"] != nil || missing == "OMIT" {
					return fail("条件需要一个名为 value 的运行时来源和明确的缺测处理")
				}
				seen := map[string]bool{}
				hasQuality := false
				for _, c := range list(branch, "cases") {
					test := publicationMap(c)
					op, v := str(test, "op"), str(test, "value")
					if op == "" {
						op = "EQ"
					}
					if seen[op+"|"+v] {
						return fail("同一比较规则不能重复")
					}
					seen[op+"|"+v] = true
					if op == "QUALITY" {
						if !slices.Contains(flowsteps.Qualities, v) || v == "GOOD" || missing != "ROUTE" {
							return fail("请绑定有效的缺测、跳过、过期或失败出口")
						}
						hasQuality = true
						continue
					}
					if kind != "NUMBER" && op != "EQ" && op != "NE" {
						return fail("大小比较只支持数值")
					}
					if _, ok := flowsteps.Literal(kind, v); !ok {
						return fail("比较值与引用类型不匹配")
					}
				}
				if missing == "ROUTE" && !hasQuality {
					return fail("请至少设置一条数据质量分支，其余异常将停止执行")
				}
			default:
				f, ok := flowsteps.FieldByKey(step.Inputs, as)
				if !ok || f.Type != kind || f.Sensitive || step.Editor != "FIELDS" || publicationMap(n["settings"])[as] != nil || missing == "OMIT" && f.Required {
					return fail("步骤输入未声明、类型不匹配、重复赋值或不能省略")
				}
			}
		}
	}
	return nil
}

// Revalidate dynamic reads when loading a frozen publication. Older graphs
// with no reads use their original validator and digest unchanged.
func ValidReads(flow Object) bool {
	if !slices.ContainsFunc(list(flow, "nodes"), func(raw any) bool {
		n := publicationMap(raw)
		if n["reads"] != nil || n["resourceSignal"] != nil {
			return true
		}
		for _, c := range list(publicationMap(n["branch"]), "cases") {
			if publicationMap(c)["op"] != nil {
				return true
			}
		}
		return false
	}) {
		return true
	}
	order := publicationOrder(flow)
	if len(order) != len(list(flow, "nodes")) || len(order) < 2 {
		return false
	}
	for _, n := range order {
		if n == nil || strings.TrimSpace(str(n, "id")) == "" || dtoGraphNode(n) != nil {
			return false
		}
	}
	return validateReads(flow, order) == nil
}
