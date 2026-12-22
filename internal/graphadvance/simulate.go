package graphadvance

import (
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/Yui100901/veyops/internal/flowruntime"
	"github.com/Yui100901/veyops/internal/flowsteps"
)

// Simulate receives only validated test data and the published graph. It has
// no Runner, transaction, vault, resource handler, clock or dispatch queue.
func Simulate(flow, inputs, event, samples object, parameters []any) ([]object, error) {
	path := &route{nodes: map[string]object{}, matches: map[string]string{}, environment: object{"runtimeInputs": parameters}}
	run := execution{route: path, trigger: event, nodes: map[string]*nodeRun{}}
	for _, raw := range list(flow["nodes"]) {
		n := obj(raw)
		id, kind := text(n["id"]), text(n["type"])
		path.nodes[id] = n
		path.graph = append(path.graph, flowruntime.Node{ID: id, Type: kind})
		run.nodes[id] = &nodeRun{status: "PENDING"}
	}
	for _, raw := range list(flow["edges"]) {
		e := obj(raw)
		path.edges = append(path.edges, flowruntime.Edge{From: text(e["from"]), To: text(e["to"]), When: text(e["when"])})
	}
	if e := path.reselect(); e != nil {
		return nil, e
	}
	for id, raw := range samples {
		step, why := flowsteps.Resolve(path.nodes[id], nil)
		out := obj(raw)
		if why != "" || step.Editor != "QUERY" || len(out) == 0 || flowsteps.Check(step.Outputs, out, false) != "" {
			return nil, ErrUnsupported
		}
		if v, ok := out["quality"]; ok && !slices.Contains(flowsteps.Qualities, text(v)) {
			return nil, ErrUnsupported
		}
		for _, v := range out {
			if flowsteps.Sensitive(v) {
				return nil, ErrUnsupported
			}
		}
	}
	rows := []object{}
	for _, id := range path.Order {
		n := path.nodes[id]
		receipt := run.nodes[id]
		row := object{"id": id, "name": n["name"], "type": n["type"]}
		rows = append(rows, row)
		if !slices.Contains(path.Selected, id) {
			row["status"], receipt.status = "SKIPPED", "SKIPPED"
			continue
		}
		blocked := slices.ContainsFunc(path.Incoming[id], func(index int) bool { return run.nodes[path.edges[index].From].status != "SUCCESS" })
		if blocked {
			row["status"], row["reason"] = "BLOCKED", "上游步骤没有可模拟的结果"
			continue
		}
		step, why := flowsteps.Resolve(n, nil)
		if why != "" {
			return nil, ErrUnsupported
		}
		values, reads, ok := run.readFields(n)
		out := object{}
		reason := ""
		switch step.Handler {
		case "START", "END", "PARALLEL", "JOIN", "LOG", "DELAY":
			// Traverse only. Do not resolve paths, write logs or start timers.
		case "CONDITION", "SWITCH":
			match := ""
			if len(reads) > 0 {
				match = judge(n, obj(reads["value"]))
			} else {
				var e error
				match, e = branch(flow, n, object{"inputs": inputs})
				if e != nil {
					return nil, e
				}
			}
			if !ok || match == "" || path.choose(id, match) != nil {
				reason = "缺少测试输入或没有匹配的数据质量出口"
				break
			}
			row["match"] = match
			_, out = branchResult(n, match)
		case "PURE":
			args := maps.Clone(values)
			if !ok {
				reason = "缺少测试输入"
				break
			}
			maps.Copy(args, obj(n["settings"]))
			if flowsteps.Check(step.Inputs, args, true) != "" {
				reason = "测试值的类型与参数不符"
				break
			}
			result, e := step.Pure(args)
			if e != nil || flowsteps.Check(step.Outputs, result, true) != "" {
				reason = "无法完成纯计算"
				break
			}
			for _, v := range result {
				if flowsteps.Sensitive(v) || privateValue.MatchString(text(v)) {
					return nil, ErrUnsupported
				}
			}
			out = result
		case "RESOURCE":
			if step.Editor == "QUERY" {
				out = obj(samples[id])
				if out == nil {
					reason = "请提供本节点的样例结果，模拟不会读取真实资源"
				} else {
					row["sample"] = true
				}
			} else {
				reason = "模拟不会控制设备、创建告警或发送通知"
			}
		default:
			reason = "此步骤需要实际执行或人工决定，模拟不会调用"
		}
		if reason != "" {
			row["status"], row["reason"] = "UNSUPPORTED", reason
			continue
		}
		data, e := json.Marshal(out)
		if e != nil || len(data) > 8192 {
			return nil, ErrUnsupported
		}
		receipt.output = sql.NullString{String: string(data), Valid: true}
		receipt.status = "SUCCESS"
		row["status"] = "SIMULATED"
	}
	return rows, nil
}
