package control

import (
	"errors"
	"maps"
	"strings"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

func resourceFieldKind(fs []nodeField, key string) string {
	for _, f := range fs {
		if f.Key != key || !flowsteps.PublicKey(key) {
			continue
		}
		switch f.Type {
		case "boolean":
			return "BOOLEAN"
		case "number", "integer":
			return "NUMBER"
		case "text", "enum":
			return "TEXT"
		}
	}
	return ""
}

func (q *request) actionCatalog(project string) ([]object, error) {
	out := []object{}
	if !q.api.Plan.Has("actions") {
		return out, nil
	}
	grants, e := q.grants(project, "")
	if e != nil {
		return nil, e
	}
	for _, g := range grants {
		if g.Subject != q.user.ID || g.Purpose != "CONTROL" && g.Purpose != "AUTOMATE" || q.liveGrant(g) != nil {
			continue
		}
		c, e := q.nodeCapability(g.Capability.ID, g.Capability.Version)
		if e != nil {
			return nil, e
		}
		var typ string
		if len(g.Targets) == 0 {
			continue
		}
		if e = q.row("select type_id from nodes where id=?", g.Targets[0]).Scan(&typ); e != nil {
			return nil, e
		}
		allowed := map[string][]any{}
		for k, vs := range g.Parameters {
			if resourceFieldKind(c.Fields, k) == "" {
				continue
			}
			for _, v := range vs {
				if !flowsteps.Sensitive(v) {
					allowed[k] = append(allowed[k], v)
				}
			}
		}
		out = append(out, object{"grantId": g.ID, "name": g.Name, "ref": g.Ref, "purpose": g.Purpose, "entryId": g.Entry, "ruleId": g.Rule, "typeId": typ,
			"count": len(g.Targets), "capability": object{"key": c.ID, "version": c.Version, "name": c.Name, "fields": c.Fields, "result": c.Result, "timeoutSeconds": c.Policy.Timeout}, "allowed": allowed})
	}
	return out, nil
}

// During preview a runtime parameter is checked against its declared type
// and a permitted example. The example is never persisted or sent. Submission
// rechecks the actual typed value and the full set of binding restrictions.
func (q *request) flowAction(in graphStart, n, inputs object, authoring bool) (nodeActionPlan, error) {
	if sceneRoleID(n) != "" {
		purpose := "CONTROL"
		if in.triggerType != "" {
			purpose = "AUTOMATE"
		}
		resolved, e := in.scene.resolveStep(n, q.user.ID, purpose, in.triggerRule, in.flowID)
		if e != nil {
			return nodeActionPlan{}, e
		}
		n = resolved
	}
	cfg := obj(n["resourceAction"])
	v, e := parseActionIntent(cfg)
	var empty nodeActionPlan
	if e != nil {
		return empty, e
	}
	if v.Capability.ID == "server.exec" {
		return empty, reject(403, "服务器命令须经过 SSH 任务和发布保护")
	}
	id := field(cfg, "grantId")
	purpose := "CONTROL"
	if in.triggerType != "" {
		purpose = "AUTOMATE"
	}
	if authoring {
		gs, e := q.grants(in.project, id)
		if e != nil {
			return empty, e
		}
		if id == "" || len(gs) != 1 {
			return empty, grantDenied()
		}
		purpose = gs[0].Purpose
	}
	g, e := q.grantFor(in.project, id, q.user.ID, purpose)
	if e != nil {
		return empty, e
	}
	act := *q
	act.grant, act.grantSource = g, "FLOW"
	if purpose == "AUTOMATE" {
		if authoring {
			in.triggerRule = g.Rule
		}
		scoped, e := q.rulePermit(in.project, id, in.triggerRule, in.flowID, g.Revision)
		if e != nil || scoped.user.ID != q.user.ID {
			return empty, grantDenied()
		}
		act = *scoped
	} else if purpose != "CONTROL" {
		return empty, grantDenied()
	}
	c, e := act.nodeCapability(v.Capability.ID, v.Capability.Version)
	if e != nil {
		return empty, e
	}
	if field(cfg, "outputField") != "" && (v.NodeID == "" || resourceFieldKind(c.Result, field(cfg, "outputField")) == "") {
		return empty, reject(400, "仅单个节点可读取约定的普通结果字段")
	}
	v.Parameters = maps.Clone(v.Parameters)
	for _, raw := range items(n["reads"]) {
		ref := obj(raw)
		k := field(ref, "as")
		allowed := g.Parameters[k]
		if ref["type"] != resourceFieldKind(c.Fields, k) || ref["onMissing"] != "FAIL" || len(allowed) == 0 || v.Parameters[k] != nil {
			return empty, reject(400, "动态输入需要匹配动作字段和授权值域")
		}
		value := allowed[0]
		if inputs != nil {
			value = inputs[k]
		}
		if !flowsteps.Scalar(field(ref, "type"), value) || flowsteps.Sensitive(value) {
			return empty, grantDenied()
		}
		v.Parameters[k] = value
	}
	for k, v := range v.Parameters {
		if resourceFieldKind(c.Fields, k) == "" || flowsteps.Sensitive(v) {
			return empty, grantDenied()
		}
	}
	return act.planNodeAction(v)
}

func actionPin(p nodeActionPlan, n object) string {
	p.Intent.Parameters = maps.Clone(p.Intent.Parameters)
	for _, r := range items(n["reads"]) {
		delete(p.Intent.Parameters, field(obj(r), "as"))
	}
	return tokenHash(encode([]any{p, n["resourceAction"], n["reads"]}))
}

func (q *request) flowResourcePins(in graphStart, flow object, authoring bool) (object, error) {
	if authoring && len(sceneRolesIn(flow)) > 0 {
		set, e := q.sceneSet(in.project, "")
		if e != nil {
			return nil, e
		}
		if e = checkSceneFlow(set.Roles, flow); e != nil {
			return nil, e
		}
	}
	pins, e := q.observationPins(in, flow, authoring)
	if e != nil {
		return nil, e
	}
	for _, raw := range items(flow["nodes"]) {
		n := obj(raw)
		if n["type"] != "RESOURCE_ACTION" || authoring && sceneRoleID(n) != "" {
			continue
		}
		if in.retryOf != "" || len(frozenServerIDs(flow, nil)) > 1 || len(items(in.inputs["serverIds"])) > 1 {
			return nil, reject(409, "资源行为不能通过整链重试或多服务器展开重复下发，请在资源任务中确认失败项")
		}
		p, e := q.flowAction(in, n, nil, authoring)
		if e != nil {
			var issue *problem
			if errors.As(e, &issue) {
				return nil, &problem{status: issue.status, message: issue.message, planIssue: object{"code": "CONFIGURATION", "flowId": in.flowID, "nodeId": n["id"], "fieldId": "resourceAction", "message": issue.message}}
			}
			return nil, e
		}
		if p.Kind != "NODE_ACTION" || p.Permit == nil || len(encode(p)) > nodePlanLimit {
			return nil, grantDenied()
		}
		pin := object{"digest": actionPin(p, n), "summary": p.summary(), "grantId": p.Permit.ID, "revision": p.Permit.Revision, "ruleId": p.Permit.Rule, "source": p.Permit.Source}
		if in.scene != nil {
			pin["scene"] = in.scene.pin
		}
		if in.triggerRule != "" {
			pin["ruleVersion"] = in.ruleVersion
		}
		pins[field(n, "id")] = pin
	}
	if e = q.operationPins(in, flow, pins, authoring); e != nil {
		return nil, e
	}
	if len(encode(pins)) > nodePlanLimit {
		return nil, reject(413, "资源执行计划过大")
	}
	return pins, nil
}

func resourceBindings(base []any, pins object) []any {
	if len(pins) == 0 {
		return base
	}
	stable := object{}
	for id, p := range pins {
		copy := maps.Clone(obj(p))
		delete(copy, "ruleVersion")
		stable[id] = copy
	}
	return append(base, stable)
}

func copyTypedResult(out object, fieldName string, v any) {
	if fieldName == "" || !flowsteps.PublicKey(fieldName) || flowsteps.Sensitive(v) {
		return
	}
	for _, kind := range []string{"NUMBER", "BOOLEAN", "TEXT"} {
		if flowsteps.Scalar(kind, v) {
			out[strings.ToLower(kind)] = v
			return
		}
	}
}
