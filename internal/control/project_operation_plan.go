package control

import (
	"errors"
	"maps"
	"slices"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

// The caller and parent are server-side facts. The HTTP form has no source,
// caller, graph version, server or environment overrides.
type operationInvocation struct {
	ID            string          `json:"operationId"`
	Revision      int64           `json:"revision"`
	Source        string          `json:"source"`
	ActorRevision string          `json:"actorRevision"`
	Caller        operationCaller `json:"caller"`
	Parent        string          `json:"parentRunId,omitempty"`
	Step          string          `json:"nodeRunId,omitempty"`
	Deadline      int64           `json:"deadlineAt,omitempty"`
}
type operationMapping struct {
	ID         string            `json:"operationId"`
	Revision   int64             `json:"revision"`
	Parameters object            `json:"parameters"`
	Outputs    map[string]string `json:"outputs"`
	Scene      string            `json:"sceneId,omitempty"`
}

func (op projectOperation) arguments(args object, scene string, reads []any) (object, error) {
	if op.Scene != (scene != "") || scene != "" && !flowPath.MatchString(scene) {
		return nil, reject(400, "请按项目操作要求选择场景实例")
	}
	params := object{}
	dynamic := map[string]string{}
	for _, r := range reads {
		name := field(obj(r), "as")
		if _, exists := args[name]; exists || dynamic[name] != "" || at(r, "onMissing") != "FAIL" {
			return nil, reject(400, "项目操作参数不可重复，缺测时必须停止")
		}
		dynamic[name] = field(obj(r), "type")
	}
	for _, p := range op.Parameters {
		v, present := args[p.Key]
		if kind, mapped := dynamic[p.Key]; mapped {
			// A pending read can never choose a target, version or grant. Probe
			// the complete immutable plan with a type-correct representative and
			// validate the actual value again before creating any child.
			typ := p.Kind
			switch p.Kind {
			case "SELECT":
				typ = "TEXT"
				v = p.Options[0]
			case "TEXT":
				v = "x"
			case "BOOLEAN":
				v = false
			case "NUMBER":
				v = float64(0)
			}
			if kind != typ {
				return nil, reject(400, "项目操作映射类型不匹配，请检查 "+p.Key)
			}
			present = true
		}
		if !present {
			if p.Required && p.Default == nil && !p.UseVariable {
				return nil, reject(400, "缺少必填操作参数 "+p.Key)
			}
			continue
		}
		if !p.Valid(v) || flowsteps.Sensitive(v) {
			return nil, reject(400, "操作参数无效，请检查 "+p.Key)
		}
		params["input:"+p.Key] = v
	}
	if len(params) != len(args)+len(dynamic) {
		return nil, reject(400, "项目操作未声明此参数")
	}
	inputs := object{"parameters": params}
	if scene != "" {
		inputs["sceneId"] = scene
	}
	if op.Server != "" {
		inputs["serverIds"] = []any{op.Server}
	}
	return inputs, validateGraphInputs(inputs)
}

// Type checks alone cannot distinguish a free-form TEXT parameter from
// a SELECT. Validate values already frozen by the caller before submission.
func (op projectOperation) checkKnownInputs(env, n object) error {
	for _, raw := range items(n["reads"]) {
		r := obj(raw)
		key := field(r, "key")
		var v any
		switch r["from"] {
		case "PARAMETER":
			v = findObject(items(env["runtimeInputs"]), "key", key)["value"]
		case "SYSTEM":
			v = at(env, "variables", key)
		case "PROJECT":
			v = at(env, "projectInputs", key)
		default:
			continue
		}
		for _, p := range op.Parameters {
			if p.Key == r["as"] && (!p.Valid(v) || flowsteps.Sensitive(v)) {
				return reject(400, "输入不符合被调用操作的参数约束，请检查 "+p.Key)
			}
		}
	}
	return nil
}

func (q *request) checkOperationTree(in graphStart, flow object) error {
	return q.operationPins(in, flow, object{}, true)
}
func (q *request) operationPins(in graphStart, flow, pins object, authoring bool) error {
	if in.callCount == nil {
		in.callCount = new(int)
	}
	for _, raw := range items(flow["nodes"]) {
		n := obj(raw)
		if n["type"] != "FLOW_CALL" || n["operationCall"] == nil {
			continue
		}
		if in.defaults || in.retryOf != "" || len(frozenServerIDs(flow, nil)) > 1 || len(items(in.inputs["serverIds"])) > 1 {
			return reject(409, "项目操作须单次预览，不能整链重试或多服务器展开")
		}
		pin, _, e := q.planOperationCall(in, n, authoring)
		if e != nil {
			var issue *problem
			if errors.As(e, &issue) {
				return &problem{status: issue.status, message: issue.message, planIssue: object{"code": "CONFIGURATION", "nodeId": n["id"], "fieldId": "operationCall", "message": issue.message}}
			}
			return e
		}
		pins[field(n, "id")] = pin
	}
	return nil
}

func (q *request) planOperationCall(parent graphStart, n object, authoring bool) (object, *scopedRun, error) {
	var cfg operationMapping
	if nodeDecode(n["operationCall"], &cfg) != nil || cfg.Parameters == nil || cfg.Outputs == nil {
		return nil, nil, reject(400, "请完整配置项目操作、修订和映射")
	}
	op, e := q.operationByID(cfg.ID)
	if e != nil {
		return nil, nil, e
	}
	caller := operationCaller{parent.project, parent.flowID}
	path := append(slices.Clone(parent.callPath), caller)
	if slices.Contains(path, operationCaller{op.Project, op.Flow}) {
		return nil, nil, reject(400, "项目操作存在直接或间接递归")
	}
	if parent.callCount == nil {
		parent.callCount = new(int)
	}
	(*parent.callCount)++
	if len(path) > 5 || *parent.callCount > 32 {
		return nil, nil, reject(400, "项目操作最多嵌套 5 层、展开 32 次")
	}
	stamp, e := q.operationAccess(op, cfg.Revision, "FLOW_CALL", caller)
	if e != nil {
		return nil, nil, e
	}
	if !maps.Equal(cfg.Outputs, op.Outputs) {
		return nil, nil, reject(409, "项目操作的结果定义已变化")
	}
	inputs, e := op.arguments(cfg.Parameters, cfg.Scene, items(n["reads"]))
	if e != nil {
		return nil, nil, e
	}
	in := &scopedRun{graphStart: op.source("FLOW_CALL"), environmentID: op.Environment, serverID: op.Server}
	if parent.callEnvironment != nil && !parent.probingCall {
		if err := op.checkKnownInputs(parent.callEnvironment, n); err != nil {
			return nil, nil, err
		}
	}
	in.inputs = inputs
	in.callHosts = parent.callHosts
	in.probingCall = parent.probingCall || len(items(n["reads"])) > 0
	in.callPath, in.callCount = path, parent.callCount
	in.operation = &operationInvocation{ID: op.ID, Revision: op.Revision, Source: "FLOW_CALL", ActorRevision: stamp, Caller: caller}
	if authoring {
		pub, e := q.currentRunPublication(in.graphStart, false)
		if e != nil {
			return nil, nil, e
		}
		if e = q.workspaceEntry(op.Project, pub.flow); e != nil {
			return nil, nil, e
		}
		return nil, in, q.checkOperationTree(in.graphStart, pub.flow)
	}
	p, preview, e := q.operationPlan(in, false)
	if e != nil {
		return nil, nil, transactionalCallError(e)
	}
	summary := object{"name": op.Name, "projectId": op.Project, "flowId": op.Flow, "version": op.Version, "revision": op.Revision, "operationId": op.ID, "pending": n["reads"], "parameters": cfg.Parameters, "scene": at(p.snapshot, "simplified", "scene"), "protected": preview["protected"] == true}
	if op.Server != "" {
		summary["serverId"] = op.Server
		summary["environmentId"] = op.Environment
		if slices.Contains(parent.callHosts, op.Server) {
			return nil, nil, reject(409, "父子运行不能互相等待同一执行服务器")
		}
	}
	if sub := obj(at(p.snapshot, "simplified", "resources")); len(sub) > 0 {
		summary["resources"] = sub
	}
	return object{"digest": selectionHash([]any{op, stamp, caller, n["operationCall"], n["reads"], preview["configurationHash"]}), "operation": summary, "timeoutSeconds": op.Timeout}, in, nil
}

// Nested planning happens under the parent's transaction. Never leak a
// child's remote probe request into the caller's project and credentials.
func transactionalCallError(e error) error {
	var a *needGraphArtifacts
	var g *needGraphGit
	var f needGraphFacts
	if errors.As(e, &a) || errors.As(e, &g) || errors.As(e, &f) {
		return reject(409, "图内项目操作需要确定的离线计划，请通过项目操作页预览需在线探测的入口")
	}
	return e
}

func (q *request) operationPlan(in *scopedRun, commit bool) (*controlRunPlan, object, error) {
	if in.environmentID != "" {
		return q.scopedPlan(in, commit)
	}
	p, e := q.prepareControlRun(in.graphStart, commit)
	if e != nil {
		return nil, nil, e
	}
	if p.server != "" || p.confirm != nil {
		return nil, nil, reject(403, "操作执行范围不一致")
	}
	return p, object{"configurationHash": selectionHash([]any{in.project, q.user.ID, in.operation, in.inputs, p.digest})}, nil
}
