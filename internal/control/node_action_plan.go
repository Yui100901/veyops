package control

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

type nodeActionPolicy struct {
	Canary         bool   `json:"canary,omitempty"`
	BatchSize      int    `json:"batchSize,omitempty"`
	SuccessPercent int    `json:"successPercent,omitempty"`
	Strategy       string `json:"strategy"`
	FailurePolicy  string `json:"failurePolicy"`
	MaxParallel    int    `json:"maxParallel"`
	ReceiptTimeout int    `json:"receiptTimeoutSeconds,omitempty"`
}

func (p nodeActionPolicy) valid(server bool) bool {
	limit := 10
	if server {
		limit = 100
	}
	if p.MaxParallel < 1 || p.MaxParallel > limit || (p.FailurePolicy != "STOP" && p.FailurePolicy != "CONTINUE") {
		return false
	}
	if server && p.ReceiptTimeout != 0 || !server && (p.ReceiptTimeout < 1 || p.ReceiptTimeout > 300) {
		return false
	}
	if p.Strategy != "BATCHED" && (p.BatchSize != 0 || p.SuccessPercent != 0 || p.Canary) {
		return false
	}
	switch p.Strategy {
	case "SEQUENTIAL":
		return p.MaxParallel == 1
	case "PARALLEL":
		return p.FailurePolicy == "CONTINUE"
	case "BATCHED":
		return p.BatchSize >= 1 && p.BatchSize <= 100 && p.SuccessPercent >= 1 && p.SuccessPercent <= 100
	default:
		return false
	}
}

type nodeActionIntent struct {
	Dynamic    *nodeSelector `json:",omitempty"`
	RetryOf    string        `json:",omitempty"`
	RetryIDs   []string      `json:",omitempty"`
	NodeID     string
	GroupID    string
	Capability nodeCapabilityRef
	Parameters object
	Policy     nodeActionPolicy
}
type nodeActionSource struct {
	Flow           *flowActionOrigin `json:"flow,omitempty"`
	Dynamic        *nodeSelector     `json:"dynamic,omitempty"`
	Kind           string            `json:"kind"`
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Revision       int64             `json:"revision"`
	MemberRevision int64             `json:"memberRevision,omitempty"`
}
type nodeActionIdentity struct {
	Routes                        []channelRoute `json:",omitempty"`
	Gateway, External, Credential string
	ReceiptRevision               int64
	Stamp                         string
}
type nodeActionPlan struct {
	Permit                           *permitProof `json:",omitempty"`
	Intent                           nodeActionIntent
	Source                           nodeActionSource
	Name, Kind, Actor, Role, SSHHash string
	Members                          []nodeGroupMember
	Identities                       []nodeActionIdentity
}

func parseActionIntent(o object) (nodeActionIntent, error) {
	var v nodeActionIntent
	target := obj(o["target"])
	v.NodeID, v.GroupID = field(target, "nodeId"), field(target, "groupId")
	if raw, ok := target["dynamic"]; ok && len(target) == 1 {
		d, err := parseSelector(raw)
		if err != nil {
			return v, err
		}
		v.Dynamic = d
	} else if len(target) != 1 || (v.NodeID == "") == (v.GroupID == "") {
		return v, reject(400, "请选择单个节点、完整节点组或动态条件中的一项")
	}
	if v.Dynamic == nil && (!validText(strings.TrimSpace(v.NodeID+v.GroupID), 1, 256) || strings.ContainsRune(v.NodeID+v.GroupID, 0)) {
		return v, reject(400, "目标编号无效")
	}
	return parseActionFields(o, v)
}
func parseActionFields(o object, v nodeActionIntent) (nodeActionIntent, error) {
	ref, err := messageCapability(o["capability"])
	if err != nil {
		return v, err
	}
	v.Capability = ref
	v.Parameters = obj(o["parameters"])
	if v.Parameters == nil {
		return v, reject(400, "动作参数需为对象")
	}
	policy := nodeActionPolicy{Strategy: "PARALLEL", FailurePolicy: "CONTINUE", MaxParallel: 4, ReceiptTimeout: 30}
	if ref.ID == "server.exec" {
		policy.ReceiptTimeout = 0
	}
	if raw, ok := o["policy"]; ok {
		settings := obj(raw)
		if settings == nil {
			return v, reject(400, "策略需为对象")
		}
		for key := range settings {
			if slices.Contains([]string{"canary", "batchSize", "successPercent"}, key) && settings["strategy"] == "BATCHED" && settings[key] != nil {
				continue
			}
			if !slices.Contains([]string{"strategy", "failurePolicy", "maxParallel", "receiptTimeoutSeconds"}, key) || key == "receiptTimeoutSeconds" && ref.ID == "server.exec" {
				return v, reject(400, "未知策略设置")
			}
		}
		if err = nodeDecode(raw, &policy); err != nil {
			return v, err
		}
		if policy.Strategy == "SEQUENTIAL" && settings["maxParallel"] == nil {
			policy.MaxParallel = 1
		}
	}
	if !policy.valid(ref.ID == "server.exec") {
		return v, reject(400, "执行模式、并发数、批次、成功率、失败策略或回执时限无效")
	}
	v.Policy = policy
	return v, nil
}

func actionConflict(code, msg string, details object) error {
	if details == nil {
		details = object{}
	}
	details["reason"] = code
	return &problem{status: 409, message: msg, details: details}
}

func (p *nodeActionPlan) summary() object {
	ref := p.Intent.Capability
	out := object{"source": p.Source, "members": p.Members, "count": len(p.Members), "taskType": p.Kind,
		"capability": object{"key": ref.ID, "version": ref.Version, "name": p.Name}, "policy": p.Intent.Policy}
	if batches := p.Intent.Policy.batches(len(p.Members)); len(batches) > 0 {
		out["batches"] = batches
	}
	if p.Intent.RetryOf != "" {
		out["sourceTaskId"] = p.Intent.RetryOf
	}
	return out
}

func (q *request) planNodeAction(intent nodeActionIntent) (nodeActionPlan, error) {
	p := nodeActionPlan{Permit: q.grant.proof(q.grantSource), Intent: intent, Actor: q.user.ID, Role: q.user.Role, Kind: "NODE_ACTION"}
	if !q.api.Plan.Has("actions") {
		return p, reject(409, "节点控制模块未启用")
	}
	var group nodeGroup
	if intent.RetryOf != "" {
		var err error
		group, err = q.loadNodeRetry(&intent, &p.Source)
		if err != nil {
			return p, err
		}
		p.Intent = intent
		p.Members = group.Members
	}
	if e := q.checkGrantIntent(intent); e != nil {
		return p, e
	}
	ref := intent.Capability
	c, err := q.nodeCapability(ref.ID, ref.Version)
	if err != nil {
		return p, err
	}
	if c.Direction != "ACTION" {
		return p, reject(400, "上报能力不提供控制动作")
	}
	if c.State != "PUBLISHED" {
		return p, actionConflict("DISABLED", "该动作版本未启用", nil)
	}
	if !q.canControlNode(nodeBinding{nodeCapability: c, Enabled: true}) {
		return p, reject(403, "无权执行此动作")
	}
	if !c.Builtin {
		if c.Policy.Approval == "INDEPENDENT" && (q.grant == nil || q.grant.Approver == "") {
			return p, reject(403, "此动作要求独立审批")
		}
		if intent.RetryOf != "" && c.Policy.Retry != "MANUAL_FAILED" {
			return p, reject(403, "该动作禁止重试")
		}
		if intent.Policy.ReceiptTimeout > c.Policy.Timeout {
			return p, reject(400, "回执时限超出能力版本限制")
		}
	}
	p.Name = c.Name
	if c.Builtin {
		p.Kind = "COMMAND"
	}
	if intent.Dynamic != nil {
		if !c.Batch {
			return p, actionConflict("BATCH_DISABLED", "该能力未允许群体控制", nil)
		}
		group, err = q.selectNodeTargets(intent.Dynamic, &p.Source)
		if err != nil {
			return p, err
		}
		p.Members = group.Members
	} else if intent.GroupID != "" {
		group, err = q.nodeGroup(intent.GroupID, false)
		if err != nil {
			return p, err
		}
		p.Source = nodeActionSource{Kind: "GROUP", ID: group.ID, Name: group.Name, Revision: group.Revision, MemberRevision: group.MemberRevision}
		p.Members = group.Members
		switch group.Composition {
		case "EMPTY":
			return p, actionConflict("EMPTY_GROUP", "空组没有可执行目标", p.summary())
		case "MIXED":
			return p, actionConflict("MIXED_TYPES", "组内有多个节点类型，无法整组控制", p.summary())
		}
		if !c.Batch {
			return p, actionConflict("BATCH_DISABLED", "该能力未允许整组控制", p.summary())
		}
	} else if intent.RetryOf == "" {
		rows, e := q.rows(`select n.id,n.name,n.type_id,t.name as type_name,n.state,n.revision from nodes n join node_types t on n.type_id=t.id where n.id=? and n.state<>'REMOVED'`, intent.NodeID)
		if e != nil {
			return p, e
		}
		if len(rows) == 0 {
			return p, reject(404, "节点不存在")
		}
		r := rows[0]
		p.Source = nodeActionSource{Kind: "NODE", ID: intent.NodeID, Name: field(r, "name"), Revision: r["revision"].(int64)}
		p.Members = []nodeGroupMember{{intent.NodeID, p.Source.Name, field(r, "type_id"), field(r, "type_name"), field(r, "state")}}
	}
	if len(p.Members) == 0 || len(p.Members) > 100 {
		return p, reject(400, "单次最多操作 100 个节点")
	}
	ids := p.ids()
	bindings, e := q.effectiveNodeBindings(ids)
	if e != nil {
		return p, e
	}
	for i, id := range ids {
		block := func(code, reason string) error {
			details := p.summary()
			details["blockedTarget"] = p.Members[i]
			details["position"] = i + 1
			return actionConflict(code, reason, details)
		}
		b, ok := findNodeBinding(bindings[id], ref.ID, ref.Version)
		if !ok || !b.Enabled {
			return p, block("NO_COMMON_ACTION", "部分目标未启用该版本的动作")
		}
		if !b.CanControl {
			return p, reject(403, "无权控制所选目标")
		}
		if b.Reason == "REVIEW_REQUIRED" {
			return p, block("REVIEW_REQUIRED", "该设备存在待核实的操作，请先确认实际结果")
		}
		if !b.Ready {
			return p, block("TARGET_NOT_READY", "部分目标已暂停或未完成接入配置")
		}
	}
	if intent.GroupID != "" || intent.Dynamic != nil || len(p.Members) > 1 {
		group.evaluate(bindings, nil)
		i := slices.IndexFunc(group.CommonActions, func(a nodeGroupAction) bool { return a.ID == ref.ID && a.Version == ref.Version && a.Ready })
		if i < 0 {
			return p, actionConflict("INCOMPATIBLE_PARAMETERS", "全组没有兼容的动作或参数范围", p.summary())
		}
		c = group.CommonActions[i].nodeCapability
	} else {
		b, _ := findNodeBinding(bindings[ids[0]], ref.ID, ref.Version)
		c = b.nodeCapability
	}
	p.Intent.Parameters, err = validateNodeInputs(bindings, ids, c, intent.Parameters)
	if err != nil {
		return p, err
	}
	if q.grant != nil && !q.grant.allowsParameters(p.Intent.Parameters) {
		return p, grantDenied()
	}

	if c.Builtin {
		if !q.api.Plan.Has("operations") {
			return p, reject(409, "运维命令模块未启用")
		}
		targets, err := q.sshTargets(ids)
		if err != nil {
			return p, err
		}
		if err = q.checkOperationTargets(targets); err != nil {
			return p, err
		}
		p.SSHHash = selectionHash(targets)
	} else if len(encode(p.Intent.Parameters)) > gatewayPacketLimit-4096 {
		return p, reject(413, "动作参数超出网关大小限制")
	}
	p.Identities, err = q.actionIdentities(ids, ref)
	return p, err
}
func (p nodeActionPlan) ids() []string {
	ids := make([]string, len(p.Members))
	for i, m := range p.Members {
		ids[i] = m.ID
	}
	return ids
}

// Compare only control configuration. Measurements and probe timestamps never
// participate. The per-node stamp is also used at the last dispatch boundary.
func (q *request) actionIdentities(ids []string, ref nodeCapabilityRef) ([]nodeActionIdentity, error) {
	rows, e := q.rows(`select n.id,n.revision,n.type_id,n.type_version,n.state,b.revision as binding_revision,b.enabled,b.limits_json,
 c.revision as capability_revision,c.state as capability_state,c.permission,d.gateway_id,d.external_id,d.revision as device_revision,
 g.credential_id,g.revision as gateway_revision,g.origin,g.address,g.status as gateway_status,k.nonce,k.status as credential_status,
 op.operation,op.parameters_json,i.revision as receipt_revision,i.status as receipt_status
 from nodes n join node_bindings b on b.node_id=n.id join node_capabilities c on c.id=b.capability_id and c.version=b.capability_version
 left join node_gateway_devices d on d.node_id=n.id left join node_gateways g on g.id=d.gateway_id
 left join credentials k on k.id=g.credential_id
 left join node_gateway_operations op on op.gateway_id=g.id and op.capability_id=c.id and op.capability_version=c.version
 left join node_identities i on i.node_id=n.id and i.capability_id=c.id and i.capability_version=c.version and i.purpose='RECEIPT'
 where c.id=? and c.version=? and n.id in (`+q.listParam()+")", ref.ID, ref.Version, encode(ids))
	if e != nil {
		return nil, e
	}
	byID := map[string]nodeActionIdentity{}
	routes, err := q.channelRoutes(ids)
	if err != nil {
		return nil, err
	}
	checked := map[string]bool{}
	for _, r := range rows {
		if links := routes[field(r, "id")][ref.ID]; len(links) > 0 {
			if len(links) != 2 || links[0].Purpose != "DISPATCH" || links[1].Purpose != "RECEIPT" {
				return nil, actionConflict("TARGET_NOT_READY", "线路不完整", nil)
			}
			for _, v := range links {
				if _, ok := q.api.protocol(v.Protocol); !ok || !v.Enabled || v.Version != ref.Version {
					return nil, actionConflict("TARGET_NOT_READY", "线路已变化", nil)
				}
			}
			send, receipt := links[0], links[1]
			byID[field(r, "id")] = nodeActionIdentity{links, send.Endpoint, send.External, send.credential, receipt.Revision, tokenHash(encode([]any{r, links, send.nonce, receipt.nonce}))}
			continue
		}
		cred := field(r, "credential_id")
		if ref.ID != "server.exec" {
			gateway, on := q.api.protocol("GATEWAY")
			callback, receive := q.api.protocol("HTTPS")
			if !on || !receive || !gateway.Allows("DISPATCH") || !callback.Allows("RECEIPT") {
				return nil, actionConflict("TARGET_NOT_READY", "HTTPS 线路未启用", nil)
			}
			if field(r, "operation") == "" || r["gateway_status"] != "ACTIVE" || r["credential_status"] != "ACTIVE" || r["receipt_status"] != "ACTIVE" {
				return nil, actionConflict("TARGET_NOT_READY", "网关或回执身份不可用", nil)
			}
			if !checked[cred] {
				_, nonce, err := q.gatewayKey(cred)
				if err != nil {
					return nil, err
				}
				if nonce != r["nonce"] {
					return nil, actionConflict("PREVIEW_STALE", "网关密钥已变化", nil)
				}
				checked[cred] = true
			}
		}
		receipt, _ := r["receipt_revision"].(int64)
		var frozen []channelRoute
		if ref.ID != "server.exec" {
			var params map[string]string
			if json.Unmarshal([]byte(field(r, "parameters_json")), &params) != nil {
				return nil, reject(409, "网关参数映射无效")
			}
			frozen = []channelRoute{
				{routeSpec: routeSpec{Purpose: "DISPATCH", Endpoint: field(r, "gateway_id"), External: field(r, "external_id"), Fields: params}, Protocol: "GATEWAY", Version: ref.Version, Enabled: true, Revision: r["device_revision"].(int64), EndpointRevision: r["gateway_revision"].(int64)},
				{routeSpec: routeSpec{Purpose: "RECEIPT", Endpoint: "https:direct", External: field(r, "id")}, Protocol: "HTTPS", Version: ref.Version, Enabled: true, Revision: receipt, EndpointRevision: receipt},
			}
		}
		byID[field(r, "id")] = nodeActionIdentity{frozen, field(r, "gateway_id"), field(r, "external_id"), cred, receipt, tokenHash(encode(r))}
	}
	out := make([]nodeActionIdentity, 0, len(ids))
	for _, id := range ids {
		value, ok := byID[id]
		if !ok {
			return nil, actionConflict("TARGET_NOT_READY", "能力绑定已变化", nil)
		}
		out = append(out, value)
	}
	return out, nil
}

func (p nodeActionPlan) stale(cause error, after nodeActionPlan) error {
	var issue *problem
	if cause != nil && (!errors.As(cause, &issue) || issue.status == 403 || issue.status >= 500) {
		return cause
	}
	changes := []string{}
	if cause != nil {
		changes = append(changes, issue.message)
	}
	if after.Source.ID == p.Source.ID {
		if !slices.Equal(p.ids(), after.ids()) {
			changes = append(changes, "目标成员或顺序发生变化")
		}
		if encode(p.Source) != encode(after.Source) {
			changes = append(changes, "来源名称或修订发生变化")
		}
		if p.Role != after.Role {
			changes = append(changes, "操作者角色已变化")
		}
		if after.SSHHash != p.SSHHash || !slices.EqualFunc(p.Identities, after.Identities, func(a, b nodeActionIdentity) bool { return a.Stamp == b.Stamp }) {
			changes = append(changes, "目标配置、凭据或接入身份已变化")
		}
	}
	if len(changes) == 0 {
		changes = append(changes, "能力或策略已发生变化")
	}
	return actionConflict("PREVIEW_STALE", "预览已失效，请重新核对", object{"changes": changes})
}
