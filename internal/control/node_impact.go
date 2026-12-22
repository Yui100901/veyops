package control

import (
	"maps"
	"slices"

	"github.com/go-chi/chi/v5"
)

// Impact previews run the actual mutation behind a savepoint. There is no
// second implementation of binding defaults, group ordering or SSH identity
// changes. None of these mutations can enqueue work or contact a target.
type nodeImpactScope struct {
	groups, nodes []string
}
type nodeSnapshot struct {
	groups     []nodeGroup
	revisions  map[string]int64
	identities map[string]string
}

func (q *request) impactScope(kind, id string) (nodeImpactScope, error) {
	var s nodeImpactScope
	if kind == "group" {
		s.groups = []string{id}
		return s, nil
	}
	s.nodes = []string{id}
	if kind == "credential" {
		rows, err := q.rows("select id from servers where credential_id=? order by id", id)
		if err != nil {
			return s, err
		}
		s.nodes = []string{}
		for _, r := range rows {
			s.nodes = append(s.nodes, field(r, "id"))
		}
	}
	rows, e := q.rows("select distinct group_id from node_group_members where node_id in ("+q.listParam()+") order by group_id", encode(s.nodes))
	if e != nil {
		return s, e
	}
	s.groups = []string{}
	for _, r := range rows {
		s.groups = append(s.groups, field(r, "group_id"))
	}
	return s, nil
}

func (q *request) nodeSnapshot(scope nodeImpactScope) (nodeSnapshot, error) {
	s := nodeSnapshot{revisions: map[string]int64{}, identities: map[string]string{}}
	if len(scope.groups) > 0 {
		groups, e := q.loadNodeGroups(scope.groups)
		if e != nil {
			return s, e
		}
		if e = q.evaluateNodeGroups(groups); e != nil {
			return s, e
		}
		s.groups = groups
	}
	ids := slices.Clone(scope.nodes)
	for _, g := range s.groups {
		ids = append(ids, g.NodeIDs...)
	}
	if len(ids) == 0 {
		return s, nil
	}
	rows, e := q.rows(`select n.id,n.revision,n.state,n.type_id,n.type_version,
 s.host,s.port,s.username,s.docker_socket_path,s.credential_id,s.host_key_fingerprint,
 c.status,c.nonce,b.capability_id,b.capability_version,b.revision as binding_revision,b.enabled
 from nodes n left join servers s on s.id=n.server_id left join credentials c on c.id=s.credential_id
 left join node_bindings b on b.node_id=n.id where n.id in (`+q.listParam()+") order by n.id,b.capability_id", encode(distinct(ids)))
	if e != nil {
		return s, e
	}
	for _, r := range rows {
		id := field(r, "id")
		s.revisions[id] = r["revision"].(int64)
		// A rename or a new reading cannot make an existing plan unsafe.
		delete(r, "revision")
		s.identities[id] = tokenHash(s.identities[id] + encode(r))
	}
	return s, nil
}

func guardNodeChange(kind string, preview bool, apply action) action {
	return func(q *request) (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		id := chi.URLParam(q.Request, "id")
		scope, e := q.impactScope(kind, id)
		if e != nil {
			return nil, e
		}
		before, e := q.nodeSnapshot(scope)
		if e != nil {
			return nil, e
		}
		if preview {
			if _, e = q.exec("savepoint node_preview"); e != nil {
				return nil, e
			}
		}
		value, e := apply(q)
		if e != nil {
			return nil, e
		}
		after, e := q.nodeSnapshot(scope)
		if e != nil {
			return nil, e
		}
		impact, e := q.nodeImpacts(scope, before, after)
		if e != nil {
			return nil, e
		}
		if preview {
			if _, e = q.exec("rollback to savepoint node_preview"); e != nil {
				return nil, e
			}
			if _, e = q.exec("release savepoint node_preview"); e != nil {
				return nil, e
			}
			return impact, nil
		}
		confirmed := q.URL.Query().Get("impactHash")
		// Never delay credential revocation. A revoked or rotated credential also
		// invalidates approvals for its previous identity in this transaction.
		if kind != "credential" && (confirmed != "" || impact.ConfirmationRequired) && confirmed != impact.Hash {
			return nil, &problem{status: 409, message: "请核对最新成员和引用影响后重新确认", details: object{"impact": impact}}
		}
		if impact.Changed {
			if e = q.pauseNodeAutomation(impact); e != nil {
				return nil, e
			}
			if e = q.audit("node.impact.apply", kind, id, object{"groupIds": scope.groups, "schedules": len(impact.Schedules), "baselines": len(impact.Baselines), "projects": len(impact.Projects), "frozen": len(impact.Frozen)}); e != nil {
				return nil, e
			}
		}
		return value, nil
	}
}

type nodeGroupDiff struct {
	Before    nodeGroup `json:"before"`
	After     nodeGroup `json:"after"`
	Added     []string  `json:"added"`
	Removed   []string  `json:"removed"`
	Reordered bool      `json:"reordered"`
	Reason    string    `json:"reason"`
}
type nodeImpact struct {
	Changed              bool            `json:"changed"`
	ConfirmationRequired bool            `json:"confirmationRequired"`
	Groups               []nodeGroupDiff `json:"groups"`
	Schedules            []object        `json:"schedules"`
	Baselines            []object        `json:"baselines"`
	Projects             []object        `json:"projects"`
	Frozen               []object        `json:"frozen"`
	Hash                 string          `json:"impactHash"`
}

func groupImpact(old, g nodeGroup, identityChanged bool) nodeGroupDiff {
	d := nodeGroupDiff{Before: old, After: g, Added: []string{}, Removed: []string{}}
	kept := []string{}
	for _, id := range old.NodeIDs {
		if slices.Contains(g.NodeIDs, id) {
			kept = append(kept, id)
		} else {
			d.Removed = append(d.Removed, id)
		}
	}
	i := 0
	for _, id := range g.NodeIDs {
		if !slices.Contains(old.NodeIDs, id) {
			d.Added = append(d.Added, id)
			continue
		}
		if kept[i] != id {
			d.Reordered = true
		}
		i++
	}
	switch {
	case old.MemberRevision == g.MemberRevision && !identityChanged:
	case g.MemberCount == 0:
		d.Reason = "节点组已清空"
	case !g.legacy():
		d.Reason = "节点组含非服务器节点"
	case len(g.CommonActions) == 0:
		d.Reason = "组内未全部启用命令执行能力"
	case !g.CanControl:
		d.Reason = "组内存在暂停、受保护或连接不可用的服务器"
	case identityChanged:
		d.Reason = "节点身份、状态或能力已变化"
	default:
		d.Reason = "节点组名单或顺序已变化"
	}
	return d
}

func (q *request) nodeImpacts(scope nodeImpactScope, before, after nodeSnapshot) (nodeImpact, error) {
	p := nodeImpact{Groups: []nodeGroupDiff{}, Schedules: []object{}, Baselines: []object{}, Projects: []object{}, Frozen: []object{}}
	members := map[string]bool{}
	for _, id := range scope.nodes {
		if before.identities[id] != after.identities[id] {
			members[id] = true
		}
	}
	reasons := map[string]string{}
	for _, old := range before.groups {
		j := slices.IndexFunc(after.groups, func(g nodeGroup) bool { return g.ID == old.ID })
		if j < 0 {
			return p, reject(409, "节点组已删除，请刷新")
		}
		g := after.groups[j]
		diff := groupImpact(old, g, slices.ContainsFunc(old.NodeIDs, func(id string) bool { return members[id] }))
		p.Groups = append(p.Groups, diff)
		if diff.Reason != "" {
			reasons[g.ID] = diff.Reason
		}
	}
	p.Changed = len(reasons) > 0 || len(members) > 0
	if p.Changed {
		if e := q.automationImpacts(&p, reasons, members); e != nil {
			return p, e
		}
		for _, id := range slices.Sorted(maps.Keys(reasons)) {
			if e := q.groupReferences(&p, id); e != nil {
				return p, e
			}
		}
	}
	p.ConfirmationRequired = len(p.Projects) > 0 || len(p.Schedules) > 0 || len(p.Baselines) > 0
	p.Hash = tokenHash(encode([]any{q.user.ID, scope.groups, scope.nodes, before.revisions, before.identities, after.revisions, after.identities, p}))
	return p, nil
}
