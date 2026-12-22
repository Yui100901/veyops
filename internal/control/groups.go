package control

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (q *request) listParam() string {
	if q.api.Database.Dialect == "postgres" {
		return "select jsonb_array_elements_text(cast(? as jsonb))"
	}
	return "select value from json_each(?)"
}
func encode(v any) string { b, _ := json.Marshal(v); return string(b) }

type nodeGroupType struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}
type nodeGroupMember struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	TypeID   string `json:"typeId"`
	TypeName string `json:"typeName"`
	State    string `json:"state"`
}
type nodeGroup struct {
	Members        []nodeGroupMember `json:"members"`
	CommonActions  []nodeGroupAction `json:"commonActions"`
	Blocked        []string          `json:"blockedReasons"`
	CanControl     bool              `json:"canControl"`
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	CreatedAt      int64             `json:"createdAt"`
	Revision       int64             `json:"revision"`
	MemberRevision int64             `json:"memberRevision"`
	NodeIDs        []string          `json:"nodeIds"`
	MemberCount    int               `json:"memberCount"`
	Types          []nodeGroupType   `json:"types"`
	Composition    string            `json:"composition"`
}

func (g *nodeGroup) addMember(id, kind, name string) {
	g.NodeIDs = append(g.NodeIDs, id)
	g.MemberCount++
	for i := range g.Types {
		if g.Types[i].ID == kind {
			g.Types[i].Count++
			return
		}
	}
	g.Types = append(g.Types, nodeGroupType{kind, name, 1})
	g.Composition = "SINGLE_TYPE"
	if len(g.Types) > 1 {
		g.Composition = "MIXED"
	}
}
func (g nodeGroup) legacy() bool {
	return len(g.Types) == 0 || len(g.Types) == 1 && g.Types[0].ID == "server"
}
func (g nodeGroup) serverGroup() object {
	return object{"id": g.ID, "name": g.Name, "description": g.Description, "serverIds": g.NodeIDs, "revision": g.Revision, "memberRevision": g.MemberRevision}
}

// Group composition always comes from the entire ordered relation. No
// visibility, transport, status or pagination filter is applied to members.
func (q *request) loadNodeGroups(ids []string) ([]nodeGroup, error) {
	query := `select g.id,g.name,g.description,g.created_at,g.revision,g.member_revision,
        n.id as member_id,n.name as member_name,n.state as member_state,n.type_id,t.name as type_name
        from server_groups g left join node_group_members m on g.id=m.group_id
        left join nodes n on m.node_id=n.id and n.state<>'REMOVED' left join node_types t on n.type_id=t.id`
	var args []any
	if ids != nil {
		query += " where g.id in (" + q.listParam() + ")"
		args = []any{encode(ids)}
	}
	rows, err := q.rows(query+" order by g.name,g.id,m.sort_order,m.created_at,m.node_id", args...)
	if err != nil {
		return nil, err
	}
	out := []nodeGroup{}
	for _, r := range rows {
		id := field(r, "id")
		if len(out) == 0 || out[len(out)-1].ID != id {
			out = append(out, nodeGroup{ID: id, Name: field(r, "name"), Description: field(r, "description"),
				CreatedAt: r["created_at"].(int64), Revision: r["revision"].(int64), MemberRevision: r["member_revision"].(int64),
				Members: []nodeGroupMember{}, NodeIDs: []string{}, Types: []nodeGroupType{}, Composition: "EMPTY"})
		}
		if r["member_id"] != nil {
			g := &out[len(out)-1]
			entry := nodeGroupMember{ID: field(r, "member_id"), Name: field(r, "member_name"), TypeID: field(r, "type_id"), TypeName: field(r, "type_name"), State: field(r, "member_state")}
			g.Members = append(g.Members, entry)
			g.addMember(entry.ID, entry.TypeID, entry.TypeName)
		}
	}
	return out, nil
}
func (q *request) nodeGroup(id string, legacy bool) (nodeGroup, error) {
	values, e := q.loadNodeGroups([]string{id})
	if e != nil {
		return nodeGroup{}, e
	}
	if len(values) == 0 {
		return nodeGroup{}, reject(404, "节点组不存在")
	}
	if legacy && !values[0].legacy() {
		return nodeGroup{}, reject(409, "该组含非服务器节点，请从节点管理查看或修改完整分组")
	}
	return values[0], nil
}

func (a *API) groupRoutes(r chi.Router) {
	// Fixed target forms freeze a roster only after a user confirms the
	// complete group. Do not accept the currently visible client subset.
	a.route(r, "POST", "server-groups/{id}/resolve", 200, operator, func(q *request) (any, error) {
		o, err := q.nodeBody("expectedMemberRevision")
		if err != nil {
			return nil, err
		}
		if err = q.graphLock(); err != nil {
			return nil, err
		}
		id := chi.URLParam(q.Request, "id")
		g, err := q.nodeGroup(id, true)
		if err != nil {
			return nil, err
		}
		if o["expectedMemberRevision"] != float64(g.MemberRevision) {
			return nil, reject(409, "分组成员已更新，请刷新后重新选择")
		}
		if _, err = q.serverGroupIDs([]string{id}, false); err != nil {
			return nil, err
		}
		return g.serverGroup(), nil
	})
	a.route(r, "GET", "server-groups", 200, signed, signedSnapshot(func(q *request) (any, error) {
		groups, e := q.loadNodeGroups(nil)
		if e != nil {
			return nil, e
		}
		out := []object{}
		for _, g := range groups {
			if g.legacy() {
				out = append(out, g.serverGroup())
			}
		}
		return out, nil
	}))
	a.route(r, "GET", "node-groups", 200, signed, signedSnapshot(func(q *request) (any, error) {
		groups, e := q.loadNodeGroups(nil)
		if e != nil {
			return nil, e
		}
		return groups, q.evaluateNodeGroups(groups)
	}))
	a.route(r, "GET", "node-groups/{id}", 200, signed, signedSnapshot(func(q *request) (any, error) {
		g, e := q.nodeGroup(chi.URLParam(q.Request, "id"), false)
		if e != nil {
			return nil, e
		}
		return q.groupView(g)
	}))
	for path, legacy := range map[string]bool{"server-groups": true, "node-groups": false} {
		save := func(q *request) (any, error) { return q.saveNodeGroup(legacy) }
		a.route(r, "POST", path, 201, admin, save)
		a.route(r, "PATCH", path+"/{id}", 200, admin, guardNodeChange("group", false, save))
		a.route(r, "POST", path+"/{id}/impact", 200, admin, guardNodeChange("group", true, save))
		a.route(r, "DELETE", path+"/{id}", 200, admin, func(q *request) (any, error) {
			if e := q.graphLock(); e != nil {
				return nil, e
			}
			g, e := q.nodeGroup(chi.URLParam(q.Request, "id"), legacy)
			if e != nil {
				return nil, e
			}
			revision := q.URL.Query().Get("expectedRevision")
			if (!legacy || revision != "") && revision != strconv.FormatInt(g.Revision, 10) {
				return nil, reject(409, "组已更新，请核对后再删除")
			}
			refs, e := q.groupAutomationRefs(g.ID)
			if e != nil {
				return nil, e
			}
			if len(refs) > 0 {
				return nil, &problem{status: 409, message: "节点组仍有关联计划或配置基线", references: refs}
			}
			return q.removeReferenced("SERVER_GROUP", g.ID)
		})
	}
}

func (q *request) groupAutomationRefs(group string) ([]object, error) {
	refs, e := q.rows("select 'BASELINE' as kind,group_id as id,version from configuration_baselines where group_id=? and current_version=1", group)
	if e != nil {
		return nil, e
	}
	schedules, e := q.rows("select id,name,revision,config_json from operation_schedules where status<>'DELETED' and config_json like ? order by id", "%"+group+"%")
	if e != nil {
		return nil, e
	}
	for _, s := range schedules {
		config, e := parseObject(s["config_json"])
		if e != nil {
			return nil, e
		}
		if slices.Contains(items(at(config, "target", "groupIds")), any(group)) {
			refs = append(refs, object{"kind": "SCHEDULE", "id": s["id"], "name": s["name"], "revision": s["revision"]})
		}
	}
	return refs, nil
}

func (q *request) validateNodeMembers(value any, legacy bool) ([]string, error) {
	raw, ok := value.([]any)
	if !ok {
		return nil, reject(400, "请提供完整的成员列表")
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, item := range raw {
		id, ok := item.(string)
		if !ok || len(id) != 36 || uuid.Validate(id) != nil {
			return nil, reject(400, "成员 ID 无效")
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) > 100 {
		return nil, reject(400, "节点组最多包含 100 个不同的成员")
	}
	if len(ids) == 0 {
		return ids, nil
	}
	query := "select count(*) from nodes where state<>'REMOVED' and id in (" + q.listParam() + ")"
	if legacy {
		query += " and type_id='server'"
	}
	var count int
	if e := q.row(query, encode(ids)).Scan(&count); e != nil {
		return nil, e
	}
	if count != len(ids) {
		return nil, reject(400, "部分成员不存在、已移除或类型不兼容")
	}
	return ids, nil
}
func (q *request) saveNodeGroup(legacy bool) (any, error) {
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	key := "nodeIds"
	if legacy {
		key = "serverIds"
	}
	o, e := q.nodeBody("name", "description", key, "expectedRevision")
	if e != nil {
		return nil, e
	}
	id := chi.URLParam(q.Request, "id")
	create := id == ""
	var current nodeGroup
	if !create {
		current, e = q.nodeGroup(id, legacy)
		if e != nil {
			return nil, e
		}
		if !legacy || o["expectedRevision"] != nil {
			if e = nodeRevision(o, current.Revision); e != nil {
				return nil, e
			}
		}
	}
	name := strings.TrimSpace(field(o, "name"))
	desc := current.Description
	if value, ok := o["description"]; ok {
		var valid bool
		desc, valid = value.(string)
		if !valid {
			return nil, reject(400, "组说明无效")
		}
	}
	if !validText(name, 1, 100) || !validText(desc, 0, 2000) {
		return nil, reject(400, "分组参数无效")
	}
	ids, e := q.validateNodeMembers(o[key], legacy)
	if e != nil {
		return nil, e
	}
	changed := !slices.Equal(ids, current.NodeIDs)
	kind := "node-group"
	if legacy {
		kind = "server-group"
	}
	action := kind + ".update"
	if create {
		id = uuid.NewString()
		action = kind + ".create"
		_, e = q.exec("insert into server_groups(id,name,description,created_at) values(?,?,?,?)", id, name, desc, now())
	} else {
		_, e = q.exec("update server_groups set name=?,description=?,revision=revision+1,member_revision=member_revision+? where id=?", name, desc, nodeBit(changed), id)
	}
	if e != nil {
		return nil, e
	}
	if changed {
		if _, e = q.exec("delete from node_group_members where group_id=?", id); e != nil {
			return nil, e
		}
		at := now()
		for i, node := range ids {
			if _, e = q.exec("insert into node_group_members(group_id,node_id,created_at,sort_order) values(?,?,?,?)", id, node, at, i); e != nil {
				return nil, e
			}
		}
	}
	g, e := q.nodeGroup(id, legacy)
	if e != nil {
		return nil, e
	}
	if e = q.audit(action, kind, id, object{"revision": g.Revision, "memberRevision": g.MemberRevision, "memberCount": g.MemberCount, "composition": g.Composition}); e != nil {
		return nil, e
	}
	if legacy {
		return g.serverGroup(), nil
	}
	return q.groupView(g)
}
