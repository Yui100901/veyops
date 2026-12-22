package control

import (
	"fmt"

	"github.com/Yui100901/veyops/internal/flowsteps"
	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/go-chi/chi/v5"
)

func (q *request) simulateGraph() (any, error) {
	project, e := resourceParam(q, "project")
	if e != nil {
		return nil, e
	}
	b, e := q.body("version", "inputs", "event", "samples")
	if e != nil {
		return nil, e
	}
	flowID := chi.URLParam(q.Request, "flow")
	if !flowPath.MatchString(flowID) || !inRange(b["version"], 1, 2147483647, true) || len(encode(b)) > 32768 {
		return nil, reject(400, "请检查入口、版本和测试数据大小")
	}
	for _, k := range []string{"inputs", "event", "samples"} {
		if _, ok := b[k]; ok && obj(b[k]) == nil {
			return nil, reject(400, "测试数据必须是对象")
		}
	}
	in := graphStart{project: project, flowID: flowID, version: int64(b["version"].(float64)), inputs: obj(b["inputs"])}
	if in.inputs == nil {
		in.inputs = object{}
	}
	if e = validateGraphInputs(in.inputs); e != nil {
		return nil, e
	}
	if !known(in.inputs, "parameters", "value") || flowsteps.Sensitive(in.inputs["value"]) {
		return nil, reject(400, "模拟仅接受条件值和公开的入口参数")
	}
	event := obj(b["event"])
	for k, v := range event {
		if !flowsteps.Scalar(flowsteps.EventFields[k], v) || flowsteps.Sensitive(v) {
			return nil, reject(400, "请使用已声明的事件字段和正确的类型")
		}
	}
	plan, e := q.entryPublication(in, false, true)
	if e != nil {
		return nil, e
	}
	// Never load the project environment, credentials, Git, approvals or a
	// device grant. A variable-backed parameter must use an explicit sample.
	start := findObject(items(plan.flow["nodes"]), "type", "START")
	defs, e := graphdraft.ReadRunParameters(obj(start["start"]))
	if e != nil {
		return nil, reject(400, "入口参数配置无效")
	}
	provided := obj(in.inputs["parameters"])
	parameters := []any{}
	variables := object{}
	pending := len(provided)
	for _, def := range defs {
		v, ok := provided["input:"+def.Key]
		if ok {
			pending--
		} else if !def.UseVariable {
			v = def.Default
		}
		if v == nil && def.Required || v != nil && (!def.Valid(v) || flowsteps.Sensitive(v)) {
			return nil, reject(400, "请填写有效的测试值 "+def.Key)
		}
		parameters = append(parameters, object{"key": def.Key, "value": v})
		if v != nil {
			variables[def.Key] = fmt.Sprint(v)
		}
	}
	if pending > 0 {
		return nil, reject(400, "测试参数未由当前入口声明")
	}
	in.inputs["parameters"] = variables
	rows, e := graphadvance.Simulate(plan.flow, in.inputs, event, obj(b["samples"]), parameters)
	if e != nil {
		return nil, reject(400, "请检查测试样例的节点、输出类型和分支设置")
	}
	return object{"simulated": true, "flowId": in.flowID, "version": in.version, "nodes": rows, "allowedSources": graphdraft.EntrySources(plan.flow)}, nil
}
