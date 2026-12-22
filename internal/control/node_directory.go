package control

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

func (a *API) nodeRoutes(r chi.Router) {
	a.nodeGatewayRoutes(r)
	a.mqttRoutes(r)
	a.socketRoutes(r)
	a.nodeReportRoutes(r)
	a.resourceEventRoutes(r)
	a.resourceLogRoutes(r)
	a.nodeActionRoutes(r)
	a.nodeReceiptRoutes(r)
	a.route(r, "GET", "nodes", 200, signed, signedSnapshot((*request).nodeDirectory))
	a.route(r, "GET", "nodes/{id}", 200, signed, signedSnapshot(func(q *request) (any, error) { return q.nodeDetail(chi.URLParam(q.Request, "id")) }))
	a.route(r, "POST", "nodes", 201, admin, saveNode)
	a.route(r, "PATCH", "nodes/{id}", 200, admin, guardNodeChange("node", false, saveNode))
	a.route(r, "POST", "nodes/{id}/impact", 200, admin, guardNodeChange("node", true, saveNode))
	a.route(r, "POST", "nodes/{id}/remove-preview", 200, admin, guardNodeChange("node", true, removeNode))
	a.route(r, "POST", "nodes/{id}/upgrade-preview", 200, admin, previewNodeUpgrade)
	a.route(r, "DELETE", "nodes/{id}", 200, admin, guardNodeChange("node", false, removeNode))
}

const nodeColumns = `select n.id,n.name,n.description,n.tags_json,n.type_id as "typeId",n.type_version as "typeVersion",n.state,n.revision,
    n.created_at as "createdAt",n.updated_at as "updatedAt",t.name as "typeName",t.category_id as "categoryId",c.name as "categoryName",
    s.host,s.status as "connectionStatus",s.last_checked_at as "lastContactAt"`
const nodeJoins = ` from nodes n join node_types t on n.type_id=t.id join node_categories c on c.id=t.category_id left join servers s on n.server_id=s.id `

func nodePageNumber(raw string, def, max int) (int, error) {
	if raw == "" {
		return def, nil
	}
	v, e := strconv.Atoi(raw)
	if e != nil || v < 1 || v > max {
		return 0, reject(400, "分页参数无效")
	}
	return v, nil
}

// Scope authorization is enforced before this snapshot is opened. Every
// filter participates in the same count and stable, de-duplicated page.
func (q *request) nodeDirectory() (any, error) {
	params := q.URL.Query()
	page, e := nodePageNumber(params.Get("page"), 1, 1000000)
	if e != nil {
		return nil, e
	}
	size, e := nodePageNumber(params.Get("pageSize"), 30, 100)
	if e != nil {
		return nil, e
	}
	where := []string{"n.state<>'REMOVED'"}
	args := []any{}
	add := func(expr string, values ...any) { where = append(where, expr); args = append(args, values...) }
	if state := params.Get("state"); state != "" {
		if !slices.Contains([]string{"ACTIVE", "PAUSED"}, state) {
			return nil, reject(400, "管理状态无效")
		}
		add("n.state=?", state)
	}
	if id := params.Get("categoryId"); id != "" {
		add("t.category_id=?", id)
	}
	if id := params.Get("typeId"); id != "" {
		add("n.type_id=?", id)
	}
	if group := params.Get("groupId"); group == "ungrouped" {
		add("not exists (select 1 from node_group_members m where m.node_id=n.id)")
	} else if group != "" {
		add("exists(select 1 from node_group_members m where m.node_id=n.id and m.group_id=?)", group)
	}
	for _, tag := range params["tag"] {
		if tag == "" {
			continue
		}
		if q.api.Database.Dialect == "postgres" {
			add("exists(select 1 from jsonb_array_elements_text(cast(n.tags_json as jsonb)) as tags(value) where tags.value=?)", tag)
		} else {
			add("exists(select 1 from json_each(n.tags_json) where value=?)", tag)
		}
	}
	if k := strings.ToLower(strings.TrimSpace(params.Get("q"))); k != "" {
		if !validText(k, 1, 160) {
			return nil, reject(400, "搜索关键词过长")
		}
		search := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(k) + "%"
		add(`lower(n.name||' '||n.id||' '||n.description||' '||coalesce(s.host,'')||' '||t.name) like ? escape '!'`, search)
	}
	from := nodeJoins + " where " + strings.Join(where, " and ")
	var total int
	if e = q.row("select count(*)"+from, args...).Scan(&total); e != nil {
		return nil, e
	}
	rows, e := q.rows(nodeColumns+from+" order by n.name,n.id limit ? offset ?", append(args, size, (page-1)*size)...)
	if e != nil {
		return nil, e
	}
	if e = q.nodeDirectoryExtras(rows); e != nil {
		return nil, e
	}
	return object{"items": rows, "total": total, "page": page, "pageSize": size}, nil
}
func (q *request) nodeDirectoryExtras(rows []object) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, field(r, "id"))
	}
	groups, e := q.rows(`select m.node_id,g.id,g.name from node_group_members m join server_groups g on m.group_id=g.id where m.node_id in (`+q.listParam()+") order by g.name,g.id", encode(ids))
	if e != nil {
		return e
	}
	byID := map[string][]object{}
	for _, g := range groups {
		id := field(g, "node_id")
		delete(g, "node_id")
		byID[id] = append(byID[id], g)
	}
	for i, r := range rows {
		var tags []string
		if e = json.Unmarshal([]byte(field(r, "tags_json")), &tags); e != nil {
			return e
		}
		r["tags"] = tags
		delete(r, "tags_json")
		r["groups"] = append([]object{}, byID[ids[i]]...)
	}
	if !q.api.Plan.Has("telemetry") {
		for _, n := range rows {
			n["summary"] = []object{}
		}
		return nil
	}
	return q.nodeReportSummaries(rows, ids)
}

func (q *request) nodeDetail(id string) (object, error) {
	rows, e := q.rows(nodeColumns+",n.properties_json"+nodeJoins+" where n.id=?", id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "节点不存在")
	}
	if e = q.nodeDirectoryExtras(rows); e != nil {
		return nil, e
	}
	n := rows[0]
	properties, e := parseObject(n["properties_json"])
	if e != nil {
		return nil, e
	}
	delete(n, "properties_json")
	if q.user.Role != "ADMIN" {
		t, err := q.nodeTemplate(field(n, "typeId"), int(n["typeVersion"].(int64)))
		if err != nil {
			return nil, err
		}
		for _, f := range t.Fields {
			if f.Type == "credential" {
				delete(properties, f.Key)
			}
		}
	}
	n["properties"] = properties
	bindings, e := q.effectiveNodeBindings([]string{id})
	if e != nil {
		return nil, e
	}
	if n["typeId"] == "server" {
		boundaries, err := q.productionBoundaries()
		if err != nil {
			return nil, err
		}
		if protectedServerIDs(boundaries)[id] {
			for i := range bindings[id] {
				bindings[id][i].CanControl = false
				bindings[id][i].Reason = "PROTECTED"
			}
		}
	}
	n["bindings"] = append([]nodeBinding{}, bindings[id]...)
	if n["typeId"] == "server" && q.user.Role == "ADMIN" && q.api.Plan.Has("servers") {
		servers, err := q.filteredServers(id, false)
		if err != nil {
			return nil, err
		}
		if len(servers) != 1 {
			return nil, reject(409, "服务器配置不完整")
		}
		n["server"] = servers[0]
	}
	return n, nil
}
