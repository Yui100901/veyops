package control

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

func planSteps(d object) []any {
	steps := []any{}
	for _, phase := range []struct{ field, key, title string }{{"preChecks", "precheck", "前置检查"}, {"steps", "", ""}, {"postChecks", "postcheck", "执行后验证"}} {
		for i, v := range items(d[phase.field]) {
			s := maps.Clone(obj(v))
			if phase.key != "" {
				s["key"] = fmt.Sprintf("%s-%d", phase.key, i+1)
				s["name"] = phase.title + " · " + field(s, "name")
				s["failurePolicy"] = "STOP"
			}
			steps = append(steps, s)
		}
	}
	return steps
}
func planChain(d object) object {
	if c := obj(d["chain"]); c != nil {
		return c
	}
	nodes, edges := []any{}, []any{}
	add := func(id, name, kind string, step object) {
		i := len(nodes)
		n := object{"id": id, "name": name, "type": kind, "x": 32 + i%3*246, "y": 42 + i/3*112}
		for _, k := range []string{"command", "timeout", "failurePolicy"} {
			if v := step[k]; v != nil {
				n[k] = v
			}
		}
		if i > 0 {
			edges = append(edges, object{"from": at(nodes[i-1], "id"), "to": id})
		}
		nodes = append(nodes, n)
	}
	add("start", "开始", "START", nil)
	for i, v := range planSteps(d) {
		add(fmt.Sprintf("step-%d", i+1), field(obj(v), "name"), "COMMAND", obj(v))
	}
	add("end", "结束", "END", nil)
	return object{"nodes": nodes, "edges": edges}
}
func valueText(v any) string {
	if v == nil {
		return ""
	}
	if n, ok := v.(float64); ok {
		b, _ := json.Marshal(n)
		return string(b)
	}
	return fmt.Sprint(v)
}
func planCanvas(chain object, params []any) object {
	old := items(chain["nodes"])
	start := findObject(old, "type", "START")
	end := findObject(old, "type", "END")
	nodes, edges, endpoints := []any{}, []any{}, []any{}
	canvas := func() object {
		return object{"model": "FLOW_V2", "templates": []any{}, "nodes": nodes, "edges": edges, "endpoints": endpoints}
	}
	if start == nil || end == nil {
		return canvas()
	}
	endID := field(end, "id")
	endpoints = append(endpoints, object{"startId": start["id"], "endId": endID})
	ends, used := map[string]bool{}, map[string]bool{}
	outgoing := map[string][]object{}
	for _, v := range old {
		n := obj(v)
		id := field(n, "id")
		used[id] = true
		ends[id] = n["type"] == "END"
	}
	for _, v := range items(chain["edges"]) {
		edge := obj(v)
		id := field(edge, "from")
		outgoing[id] = append(outgoing[id], edge)
	}
	unique := func(prefix string) string {
		for i := 1; ; i++ {
			id := prefix + "-" + strconv.Itoa(i)
			if !used[id] {
				used[id] = true
				return id
			}
		}
	}
	destination := func(e object) string {
		id := field(e, "to")
		if ends[id] {
			return endID
		}
		return id
	}
	variables := []any{}
	var bindings strings.Builder
	for _, v := range params {
		p := obj(v)
		name := field(p, "name")
		variables = append(variables, object{"key": "OP_PARAM_" + name, "value": valueText(p["defaultValue"]), "allowOverride": true})
		fmt.Fprintf(&bindings, "export VEYOPS_PARAM_%s=\"${OP_PARAM_%s:-}\"\n", name, name)
	}
	coord := func(v any) int {
		switch n := v.(type) {
		case int:
			return n
		case float64:
			return int(math.Floor(n + .5))
		}
		return 0
	}
	fallbackID := ""
	for _, v := range old {
		n := obj(v)
		id := field(n, "id")
		if ends[id] && id != endID {
			continue
		}
		name := []rune(field(n, "name"))
		x, y := coord(n["x"]), coord(n["y"])
		base := object{"id": id, "name": string(name[:min(100, len(name))]), "position": object{"x": x, "y": y}}
		links := outgoing[id]
		switch n["type"] {
		case "CONDITION":
			cases := []object{}
			fallback := ""
			for _, edge := range links {
				if edge["when"] == nil {
					fallback = destination(edge)
				} else {
					cases = append(cases, edge)
				}
			}
			for i := 0; i < len(cases); i += 10 {
				chunk := cases[i:min(i+10, len(cases))]
				matches := []any{}
				for j, edge := range chunk {
					label := "match-" + strconv.Itoa(j+1)
					matches = append(matches, object{"id": label, "value": edge["when"]})
					edges = append(edges, object{"from": id, "to": destination(edge), "when": "CASE:" + label})
				}
				nodes = append(nodes, object{"id": id, "name": base["name"], "position": object{"x": x, "y": y + i/10*100}, "type": "CONDITION", "branch": object{"targetFact": n["fact"], "cases": matches}})
				next := fallback
				if i+10 < len(cases) {
					next = unique("condition-next")
				} else if next == "" {
					if fallbackID == "" {
						fallbackID = unique("unmatched-target")
						nodes = append(nodes, object{"id": fallbackID, "name": "目标系统不受支持", "type": "FUNCTION", "operation": "SHELL", "shell": object{"command": "printf '%s\\n' '没有匹配的目标系统或包管理器' >&2; exit 1"}, "position": object{"x": coord(end["x"]), "y": coord(end["y"]) + 100}})
						edges = append(edges, object{"from": fallbackID, "to": endID})
					}
					next = fallbackID
				}
				edges = append(edges, object{"from": id, "to": next, "when": "DEFAULT"})
				id = next
			}
			continue
		case "COMMAND":
			shell := object{"command": bindings.String() + field(n, "command"), "continueOnFailure": n["failurePolicy"] == "CONTINUE"}
			if v := n["timeout"]; v != nil {
				shell["timeout"] = v
			}
			base["type"], base["operation"], base["shell"] = "FUNCTION", "SHELL", shell
		case "START":
			base["type"] = "START"
			if len(variables) > 0 {
				base["start"] = object{"variables": variables}
			}
		case "END":
			base["type"], base["finish"] = "END", object{"workspaceRetention": "KEEP_ON_FAILURE"}
		}
		nodes = append(nodes, base)
		for _, edge := range links {
			edges = append(edges, object{"from": edge["from"], "to": destination(edge)})
		}
	}
	return canvas()
}
func presentPlan(d object) object {
	d = maps.Clone(d)
	for _, k := range []string{"preChecks", "postChecks", "parameters"} {
		if d[k] == nil {
			d[k] = []any{}
		}
	}
	d["osRequirements"] = firstValue(d["osRequirements"], "")
	params := items(d["parameters"])
	d["legacyParameters"] = params
	canvas := obj(d["canvas"])
	d["sharedExecution"] = canvas != nil
	if canvas == nil {
		chain := planChain(d)
		d["chain"] = chain
		canvas = planCanvas(chain, params)
		d["canvas"] = canvas
	}
	if d["entryStartId"] == nil {
		if e := items(canvas["endpoints"]); len(e) > 0 {
			d["entryStartId"] = at(e[0], "startId")
		}
	}
	if d["sharedExecution"] == true {
		vars := items(at(findObject(items(canvas["nodes"]), "id", field(d, "entryStartId")), "start", "variables"))
		out := slices.Clone(params)
		for _, v := range vars {
			p := obj(v)
			key := field(p, "key")
			if p["allowOverride"] == true && field(p, "credentialId") == "" && !slices.ContainsFunc(params, func(v any) bool { return "OP_PARAM_"+field(obj(v), "name") == key }) {
				out = append(out, object{"name": "var:" + key, "type": "STRING", "defaultValue": firstValue(p["value"], "")})
			}
		}
		d["parameters"] = out
	}
	return d
}
