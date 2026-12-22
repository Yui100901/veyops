package control

import (
	"slices"
)

type nodeGroupAction struct {
	nodeCapability
	Ready   bool     `json:"ready"`
	Blocked []string `json:"blockedReasons"`
}

// Contracts must already refer to one immutable version. Intersect only the
// per-instance restrictions, retaining first-member order for enum options.
func intersectNodeFields(left, right []nodeField) ([]nodeField, bool) {
	if len(left) != len(right) {
		return nil, false
	}
	out := append([]nodeField{}, left...)
	for i, other := range right {
		f := &out[i]
		if f.Key != other.Key || f.Type != other.Type || f.Unit != other.Unit {
			return nil, false
		}
		if other.Min != nil && (f.Min == nil || *other.Min > *f.Min) {
			f.Min = other.Min
		}
		if other.Max != nil && (f.Max == nil || *other.Max < *f.Max) {
			f.Max = other.Max
		}
		if f.Min != nil && f.Max != nil && *f.Min > *f.Max {
			return nil, false
		}
		if f.Type == "enum" {
			f.Options = slices.DeleteFunc(slices.Clone(f.Options), func(v string) bool { return !slices.Contains(other.Options, v) })
			if len(f.Options) == 0 {
				return nil, false
			}
		}
		if f.Default != nil && !f.accepts(f.Default) {
			f.Default = nil
			f.Required = true
		}
		f.Required = f.Required || other.Required
	}
	return out, true
}

func (b nodeBinding) batchAction() bool {
	return b.Enabled && b.State == "PUBLISHED" && b.Direction == "ACTION" && b.Batch
}
func findNodeBinding(bindings []nodeBinding, id string, version int) (nodeBinding, bool) {
	for _, b := range bindings {
		if b.ID == id && b.Version == version {
			return b, true
		}
	}
	return nodeBinding{}, false
}
func (g *nodeGroup) evaluate(bindings map[string][]nodeBinding, protected map[string]bool) {
	g.CommonActions = []nodeGroupAction{}
	g.Blocked = []string{}
	g.CanControl = false
	switch g.Composition {
	case "EMPTY":
		g.Blocked = []string{"EMPTY_GROUP"}
		return
	case "MIXED":
		g.Blocked = []string{"MIXED_TYPES"}
		return
	}
	incompatible := false
	for _, seed := range bindings[g.NodeIDs[0]] {
		if !seed.batchAction() {
			continue
		}
		common := nodeGroupAction{nodeCapability: seed.nodeCapability, Blocked: []string{}}
		allowed, ready, shared, restricted := true, true, true, false
		review := false
		for _, id := range g.NodeIDs {
			b, ok := findNodeBinding(bindings[id], seed.ID, seed.Version)
			if !ok || !b.batchAction() {
				shared = false
				break
			}
			fields, ok := intersectNodeFields(common.Fields, b.Fields)
			if !ok {
				shared = false
				incompatible = true
				break
			}
			common.Fields = fields
			allowed = allowed && b.CanControl
			ready = ready && b.Ready
			review = review || b.Reason == "REVIEW_REQUIRED"
			restricted = restricted || protected[id]
		}
		if !shared {
			continue
		}
		switch {
		case !allowed:
			common.Blocked = []string{"FORBIDDEN"}
		case restricted:
			common.Blocked = []string{"PROTECTED_TARGET"}
		case review:
			common.Blocked = []string{"REVIEW_REQUIRED"}
		case !ready:
			common.Blocked = []string{"TARGET_NOT_READY"}
		default:
			common.Ready = true
			g.CanControl = true
		}
		g.CommonActions = append(g.CommonActions, common)
	}
	if len(g.CommonActions) == 0 {
		if incompatible {
			g.Blocked = []string{"INCOMPATIBLE_PARAMETERS"}
		} else {
			g.Blocked = []string{"NO_COMMON_ACTION"}
		}
	} else if !g.CanControl {
		for _, a := range g.CommonActions {
			g.Blocked = append(g.Blocked, a.Blocked...)
		}
		g.Blocked = distinct(g.Blocked)
	}
}
func (q *request) evaluateNodeGroups(groups []nodeGroup) error {
	ids := []string{}
	hasServers := false
	for _, g := range groups {
		if g.Composition == "SINGLE_TYPE" {
			ids = append(ids, g.NodeIDs...)
			hasServers = hasServers || g.legacy()
		}
	}
	bindings, e := q.effectiveNodeBindings(distinct(ids))
	if e != nil {
		return e
	}
	var protected map[string]bool
	if hasServers {
		boundaries, e := q.productionBoundaries()
		if e != nil {
			return e
		}
		protected = protectedServerIDs(boundaries)
	}
	for i := range groups {
		groups[i].evaluate(bindings, protected)
	}
	return nil
}
func (q *request) groupView(g nodeGroup) (nodeGroup, error) {
	groups := []nodeGroup{g}
	if e := q.evaluateNodeGroups(groups); e != nil {
		return nodeGroup{}, e
	}
	return groups[0], nil
}

// Validate every selected group before de-duplicating across groups.
// Administrative features need the complete active set, but not SSH
// credentials. Command and plan callers additionally verify server.exec.
func (q *request) serverGroupIDs(ids []string, command bool) ([]string, error) {
	groups, e := q.loadNodeGroups(distinct(ids))
	if e != nil {
		return nil, e
	}
	byID := make(map[string]nodeGroup, len(groups))
	for _, g := range groups {
		byID[g.ID] = g
	}
	result := []string{}
	for _, id := range distinct(ids) {
		g, ok := byID[id]
		if !ok || g.Composition == "EMPTY" {
			return nil, reject(400, "目标组为空或已失效，请重新选择")
		}
		if !g.legacy() {
			return nil, reject(400, "该操作只接受完整的纯服务器组，请在节点管理中调整分组")
		}
		result = append(result, g.NodeIDs...)
	}
	result = distinct(result)
	if len(result) > 100 {
		return nil, reject(400, "单次最多操作 100 个不同的目标")
	}
	if len(result) > 0 {
		var active int
		if e = q.row("select count(*) from servers where is_active=1 and id in ("+q.listParam()+")", encode(result)).Scan(&active); e != nil {
			return nil, e
		}
		if active != len(result) {
			return nil, reject(400, "组内存在暂停或不可用的服务器，已拒绝整组操作")
		}
		if command {
			targets := make([]sshTarget, 0, len(result))
			for _, id := range result {
				targets = append(targets, sshTarget{ID: id})
			}
			if e = q.checkCommandCapabilities(targets); e != nil {
				return nil, e
			}
		}
	}
	return result, nil
}

// Validate the normalized group input against each original instance too.
// Optional defaults must produce the same command for every member.
func validateNodeInputs(bindings map[string][]nodeBinding, ids []string, capability nodeCapability, input object) (object, error) {
	normalized, err := nodeValues(capability.Fields, input, true)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		b, ok := findNodeBinding(bindings[id], capability.ID, capability.Version)
		if !ok || b.Direction != "ACTION" || !b.CanControl {
			return nil, reject(403, "目标动作未授权")
		}
		if !b.Ready {
			return nil, reject(409, "目标尚未就绪")
		}
		values, err := nodeValues(b.Fields, normalized, true)
		if err != nil || encode(values) != encode(normalized) {
			return nil, reject(400, "各成员的参数约束不兼容")
		}
	}
	return normalized, nil
}
