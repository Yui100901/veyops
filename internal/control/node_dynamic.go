package control

import (
	"slices"
	"strings"
)

// Dynamic scopes are declarative. A client can never supply resolved members,
// pagination, an activity filter, or the authority under which to resolve them.
type nodeSelector struct {
	TypeID  string   `json:"typeId"`
	GroupID string   `json:"groupId,omitempty"`
	Tags    []string `json:"tags,omitempty"`
}

func parseSelector(v any) (*nodeSelector, error) {
	o := obj(v)
	for k := range o {
		if k != "typeId" && k != "groupId" && k != "tags" {
			return nil, reject(400, "动态目标只允许类型、节点组范围及标签")
		}
	}
	_, hasScope := o["groupId"]
	d := nodeSelector{TypeID: field(o, "typeId"), GroupID: field(o, "groupId")}
	if d.TypeID != "server" && !validNodeKey(d.TypeID) {
		return nil, reject(400, "节点类型标识无效")
	}
	if hasScope && (!validText(strings.TrimSpace(d.GroupID), 1, 256) || strings.ContainsRune(d.GroupID, 0)) {
		return nil, reject(400, "请选择有效的节点类型及分组范围")
	}
	if raw, ok := o["tags"]; ok {
		tags, e := nodeTags(raw)
		if e != nil {
			return nil, e
		}
		for _, tag := range tags {
			if strings.ContainsRune(tag, 0) {
				return nil, reject(400, "标签无效")
			}
		}
		slices.Sort(tags)
		d.Tags = tags
	}
	return &d, nil
}
func (q *request) nodeTagCondition() string {
	if q.api.Database.Dialect == "postgres" {
		return "exists(select 1 from jsonb_array_elements_text(cast(n.tags_json as jsonb)) as tags(value) where tags.value=?)"
	}
	return "exists(select 1 from json_each(n.tags_json) where value=?)"
}

// Resolve the full typed set first. A missing, disabled or incompatible
// binding must block the entire action, even if every other binding works.
func (q *request) selectNodeTargets(d *nodeSelector, src *nodeActionSource) (nodeGroup, error) {
	var group nodeGroup
	*src = nodeActionSource{Kind: "DYNAMIC", ID: selectionHash(d), Name: "动态筛选", Dynamic: d}
	query := `select n.id,n.name,n.type_id,t.name as type_name,n.state,count(*) over() as total
 from nodes n join node_types t on t.id=n.type_id`
	args := []any{}
	order := "n.id"
	if d.GroupID != "" {
		scope, err := q.nodeGroup(d.GroupID, false)
		if err != nil {
			return group, err
		}
		if scope.Composition == "MIXED" {
			return group, actionConflict("MIXED_TYPES", "混合节点组不能作为群控范围，请选择同类型节点组", nil)
		}
		if len(scope.Types) > 0 && scope.Types[0].ID != d.TypeID {
			return group, actionConflict("TYPE_MISMATCH", "节点组与所选类型不匹配", nil)
		}
		src.Name += " · " + scope.Name
		src.Revision = scope.Revision
		src.MemberRevision = scope.MemberRevision
		query += " join node_group_members m on m.node_id=n.id and m.group_id=?"
		args = append(args, d.GroupID)
		order = "m.sort_order,m.created_at,n.id"
	}
	query += " where n.state<>'REMOVED' and n.type_id=?"
	args = append(args, d.TypeID)
	for _, tag := range d.Tags {
		query += " and " + q.nodeTagCondition()
		args = append(args, tag)
	}
	// count(*) is taken before limiting materialization. A larger selection
	// can only result in a rejection, never a partially resolved plan.
	rows, e := q.rows(query+" order by "+order+" limit 100", args...)
	if e != nil {
		return group, e
	}
	if len(rows) == 0 {
		return group, actionConflict("NO_MATCHES", "没有满足全部条件的节点", object{"count": 0, "source": src})
	}
	if n := rows[0]["total"].(int64); n > 100 {
		return group, actionConflict("TOO_MANY_TARGETS", "命中超过 100 个节点，请缩小范围", object{"count": n, "source": src})
	}
	if d.GroupID == "" {
		src.Name += " · " + field(rows[0], "type_name")
	}
	for _, r := range rows {
		m := nodeGroupMember{field(r, "id"), field(r, "name"), field(r, "type_id"), field(r, "type_name"), field(r, "state")}
		if q.grant != nil && !slices.Contains(q.grant.Targets, m.ID) {
			return nodeGroup{}, grantDenied()
		}
		group.addMember(m.ID, m.TypeID, m.TypeName)
		group.Members = append(group.Members, m)
	}
	return group, nil
}
