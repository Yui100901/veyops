package control

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

type nodeCapability struct {
	Policy     capabilityPolicy `json:"policy"`
	ID         string           `json:"id"`
	Version    int              `json:"version"`
	Name       string           `json:"name"`
	State      string           `json:"state"`
	Direction  string           `json:"direction"`
	Adapter    string           `json:"adapter"`
	Permission string           `json:"permission"`
	Batch      bool             `json:"batch"`
	Fields     []nodeField      `json:"fields"`
	Result     []nodeField      `json:"result"`
	Builtin    bool             `json:"builtin"`
	Revision   int64            `json:"revision"`
}
type nodeTemplate struct {
	ID           string              `json:"id"`
	Version      int                 `json:"version"`
	Name         string              `json:"name"`
	CategoryID   string              `json:"categoryId"`
	State        string              `json:"state"`
	Fields       []nodeField         `json:"fields"`
	Defaults     []nodeCapabilityRef `json:"defaults"`
	Summary      []nodeSummaryField  `json:"summary"`
	Builtin      bool                `json:"builtin"`
	Revision     int64               `json:"revision"`
	TypeRevision int64               `json:"typeRevision"`
}

func (q *request) nodeCapabilities(id string, version int) ([]nodeCapability, error) {
	query := `select id,version,name,state,direction,adapter,permission,batch,fields_json,result_json,builtin,revision,policy_json from node_capabilities`
	var args []any
	if id != "" {
		query += " where id=? and version=?"
		args = []any{id, version}
	}
	rows, err := q.db().QueryContext(q.Context(), q.bind(query+" order by id,version desc"), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []nodeCapability{}
	for rows.Next() {
		var c nodeCapability
		var fs, rs, policy string
		var batch, builtin int
		if err = rows.Scan(&c.ID, &c.Version, &c.Name, &c.State, &c.Direction, &c.Adapter, &c.Permission, &batch, &fs, &rs, &builtin, &c.Revision, &policy); err != nil {
			return nil, err
		}
		c.Builtin = builtin == 1
		if err = c.readPolicy(policy); err != nil {
			return nil, err
		}
		c.Batch = batch == 1
		if err = json.Unmarshal([]byte(fs), &c.Fields); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(rs), &c.Result); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
func (q *request) nodeCapability(id string, version int) (nodeCapability, error) {
	if id == "" || version < 1 {
		return nodeCapability{}, reject(400, "能力标识或版本无效")
	}
	values, err := q.nodeCapabilities(id, version)
	if err != nil {
		return nodeCapability{}, err
	}
	if len(values) == 0 {
		return nodeCapability{}, reject(404, "能力版本不存在")
	}
	return values[0], nil
}
func (q *request) nodeTemplates(id string, version int) ([]nodeTemplate, error) {
	query := `select t.id,v.version,t.name,t.category_id,v.state,v.fields_json,v.summary_json,t.builtin,v.revision,t.revision
        from node_types t join node_type_versions v on v.type_id=t.id`
	bindings := `select type_id,type_version,capability_id,capability_version from node_type_capabilities`
	var args []any
	if id != "" {
		query += " where t.id=? and v.version=?"
		bindings += " where type_id=? and type_version=?"
		args = []any{id, version}
	}
	defaults, err := q.rows(bindings+" order by position", args...)
	if err != nil {
		return nil, err
	}
	byType := map[nodeCapabilityRef][]nodeCapabilityRef{}
	for _, row := range defaults {
		key := nodeCapabilityRef{field(row, "type_id"), int(row["type_version"].(int64))}
		byType[key] = append(byType[key], nodeCapabilityRef{field(row, "capability_id"), int(row["capability_version"].(int64))})
	}
	rows, err := q.db().QueryContext(q.Context(), q.bind(query+" order by t.id,v.version desc"), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []nodeTemplate{}
	for rows.Next() {
		var t nodeTemplate
		var fs, summary string
		var builtin int
		if err = rows.Scan(&t.ID, &t.Version, &t.Name, &t.CategoryID, &t.State, &fs, &summary, &builtin, &t.Revision, &t.TypeRevision); err != nil {
			return nil, err
		}
		t.Builtin = builtin == 1
		if err = json.Unmarshal([]byte(fs), &t.Fields); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(summary), &t.Summary); err != nil {
			return nil, err
		}
		t.Defaults = append([]nodeCapabilityRef{}, byType[nodeCapabilityRef{t.ID, t.Version}]...)
		out = append(out, t)
	}
	return out, rows.Err()
}
func (q *request) nodeTemplate(id string, version int) (nodeTemplate, error) {
	if id == "" || version < 1 {
		return nodeTemplate{}, reject(400, "类型标识或版本无效")
	}
	values, err := q.nodeTemplates(id, version)
	if err != nil {
		return nodeTemplate{}, err
	}
	if len(values) == 0 {
		return nodeTemplate{}, reject(404, "节点类型版本不存在")
	}
	return values[0], nil
}

func nodeVersionPath(q *request) (string, int, error) {
	id := chi.URLParam(q.Request, "id")
	v, err := strconv.Atoi(chi.URLParam(q.Request, "version"))
	if err != nil || v <= 0 || v > 1000000 || !nodeKey.MatchString(id) {
		return "", 0, reject(400, "无效标识或版本")
	}
	return id, v, nil
}
func nodeInt(value any) int {
	n, ok := value.(float64)
	if !ok || float64(int(n)) != n || n < 1 || n > 1000000 {
		return 0
	}
	return int(n)
}
func nodeBit(v bool) int {
	if v {
		return 1
	}
	return 0
}
func nodeRevision(o object, actual int64) error {
	if o["expectedRevision"] != float64(actual) {
		return &problem{status: 409, message: "配置已更新，请重新加载并核对修改", details: object{"revision": actual}}
	}
	return nil
}

func (a *API) nodeCatalogRoutes(r chi.Router) {
	a.nodeRouteHandlers(r)
	a.route(r, "GET", "node-categories", 200, signed, signedSnapshot(func(q *request) (any, error) {
		rows, e := q.rows("select id,name,builtin,revision from node_categories order by name,id")
		for _, v := range rows {
			v["builtin"] = v["builtin"] == int64(1)
		}
		return rows, e
	}))
	a.route(r, "POST", "node-categories", 201, admin, saveNodeCategory)
	a.route(r, "PATCH", "node-categories/{id}", 200, admin, saveNodeCategory)
	a.route(r, "GET", "node-types", 200, signed, signedSnapshot(func(q *request) (any, error) { return q.nodeTemplates("", 0) }))
	a.route(r, "GET", "node-capabilities", 200, signed, signedSnapshot(func(q *request) (any, error) { return q.nodeCapabilities("", 0) }))
	a.route(r, "POST", "node-types", 201, admin, saveNodeTemplate)
	a.route(r, "PATCH", "node-types/{id}", 200, admin, renameNodeType)
	a.route(r, "PATCH", "node-types/{id}/{version}", 200, admin, saveNodeTemplate)
	a.route(r, "POST", "node-capabilities", 201, admin, saveNodeCapability)
	a.route(r, "PATCH", "node-capabilities/{id}/{version}", 200, admin, saveNodeCapability)
	for kind, path := range map[string]string{"category": "node-categories/{id}", "type": "node-types/{id}/{version}", "capability": "node-capabilities/{id}/{version}"} {
		if kind != "category" {
			a.route(r, "GET", path, 200, signed, signedSnapshot(func(q *request) (any, error) {
				id, v, e := nodeVersionPath(q)
				if e != nil {
					return nil, e
				}
				if kind == "type" {
					return q.nodeTemplate(id, v)
				}
				return q.nodeCapability(id, v)
			}))
		}
		a.route(r, "GET", path+"/references", 200, admin, readSnapshot(admin, func(q *request) (any, error) { return q.nodeDefinitionUsage(kind, false) }))
		a.route(r, "DELETE", path, 200, admin, func(q *request) (any, error) { return q.nodeDefinitionUsage(kind, true) })
	}
}

func (q *request) nodeDefinitionUsage(kind string, remove bool) (any, error) {
	if remove {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
	}
	id := chi.URLParam(q.Request, "id")
	v := 0
	var e error
	if kind != "category" {
		id, v, e = nodeVersionPath(q)
		if e != nil {
			return nil, e
		}
	}
	var refs []object
	var builtin bool
	var revision int64
	switch kind {
	case "category":
		rows, err := q.rows("select builtin,revision from node_categories where id=?", id)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, reject(404, "分类不存在")
		}
		builtin = rows[0]["builtin"] == int64(1)
		revision = rows[0]["revision"].(int64)
		refs, e = q.rows("select 'TYPE' as kind,id,name from node_types where category_id=? order by id", id)
	case "type":
		t, err := q.nodeTemplate(id, v)
		if err != nil {
			return nil, err
		}
		builtin = t.Builtin
		revision = t.Revision
		refs, e = q.rows("select 'NODE' as kind,id,name,state from nodes where type_id=? and type_version=? order by id", id, v)
	case "capability":
		c, err := q.nodeCapability(id, v)
		if err != nil {
			return nil, err
		}
		builtin = c.Builtin
		revision = c.Revision
		refs, e = q.rows(`select 'TYPE' as kind,t.id,t.name,b.type_version as version from node_types t join node_type_capabilities b on b.type_id=t.id where b.capability_id=? and b.capability_version=?
            union all select 'NODE',n.id,n.name,n.type_version from nodes n join node_bindings b on b.node_id=n.id where b.capability_id=? and b.capability_version=?
 union all select 'GATEWAY',g.id,g.name,b.capability_version from node_gateways g join node_gateway_operations b on b.gateway_id=g.id where b.capability_id=? and b.capability_version=?
 union all select 'REPORT',n.id,n.name,l.capability_version from node_report_latest l join nodes n on n.id=l.node_id where l.capability_id=? and l.capability_version=?
 union all select distinct 'NODE_ACTION',t.id,t.name,d.capability_version from node_action_targets d join tasks t on t.id=d.task_id where d.capability_id=? and d.capability_version=? order by 1,2`, id, v, id, v, id, v, id, v, id, v)
	}
	if e != nil {
		return nil, e
	}
	if !remove {
		return refs, nil
	}
	if builtin {
		return nil, reject(403, "内置定义不可删除")
	}
	if len(refs) > 0 {
		return nil, &problem{status: 409, message: "定义仍在使用，请先处理引用", references: refs}
	}
	if expected := q.URL.Query().Get("expectedRevision"); expected != "" && expected != strconv.FormatInt(revision, 10) {
		return nil, reject(409, "定义已更新")
	}
	switch kind {
	case "category":
		_, e = q.exec("delete from node_categories where id=?", id)
	case "type":
		_, e = q.exec("delete from node_type_versions where type_id=? and version=?", id, v)
		if e == nil {
			_, e = q.exec("delete from node_types where id=? and not exists(select 1 from node_type_versions where type_id=?)", id, id)
		}
	case "capability":
		_, e = q.exec("delete from node_capabilities where id=? and version=?", id, v)
	}
	if e != nil {
		return nil, e
	}
	return success(), q.audit("node."+kind+".delete", "node-"+kind, id, object{"version": v})
}

func saveNodeCategory(q *request) (any, error) {
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	o, e := q.nodeBody("id", "name", "expectedRevision")
	if e != nil {
		return nil, e
	}
	id := chi.URLParam(q.Request, "id")
	create := id == ""
	if create {
		id = field(o, "id")
	} else if _, has := o["id"]; has {
		return nil, reject(400, "分类标识不可变更")
	}
	name := strings.TrimSpace(field(o, "name"))
	if !validNodeKey(id) || !validText(name, 1, 80) {
		return nil, reject(400, "分类名称或标识无效")
	}
	var duplicate bool
	if e = q.row("select exists(select 1 from node_categories where name=? and id<>?)", name, id).Scan(&duplicate); e != nil {
		return nil, e
	}
	if duplicate {
		return nil, reject(409, "分类名称已存在")
	}
	if create {
		res, err := q.exec("insert into node_categories(id,name) values(?,?) on conflict(id) do nothing", id, name)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, reject(409, "分类标识已存在")
		}
	} else {
		rows, err := q.rows("select builtin,revision from node_categories where id=?", id)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, reject(404, "分类不存在")
		}
		if rows[0]["builtin"] == int64(1) {
			return nil, reject(403, "内置分类不可编辑")
		}
		if e = nodeRevision(o, rows[0]["revision"].(int64)); e != nil {
			return nil, e
		}
		if _, e = q.exec("update node_categories set name=?,revision=revision+1 where id=?", name, id); e != nil {
			return nil, e
		}
	}
	var rev int64
	if e = q.row("select revision from node_categories where id=?", id).Scan(&rev); e != nil {
		return nil, e
	}
	return object{"id": id, "name": name, "revision": rev, "builtin": false}, q.audit("node.category.save", "node-category", id, object{"revision": rev})
}

func (q *request) validateNodeTypeMeta(id, name, category string) error {
	if !validNodeKey(id) || !validText(strings.TrimSpace(name), 1, 100) {
		return reject(400, "节点类型名称或标识无效")
	}
	var ok, dupe bool
	if e := q.row("select exists(select 1 from node_categories where id=?),exists(select 1 from node_types where name=? and id<>?)", category, name, id).Scan(&ok, &dupe); e != nil {
		return e
	}
	if !ok {
		return reject(400, "请选择有效分类")
	}
	if dupe {
		return reject(409, "类型名称已存在")
	}
	return nil
}
func renameNodeType(q *request) (any, error) {
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	o, e := q.nodeBody("name", "categoryId", "expectedRevision")
	if e != nil {
		return nil, e
	}
	id := chi.URLParam(q.Request, "id")
	rows, e := q.rows("select name,category_id,builtin,revision from node_types where id=?", id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "节点类型不存在")
	}
	t := rows[0]
	if t["builtin"] == int64(1) {
		return nil, reject(403, "内置类型不可修改")
	}
	if e = nodeRevision(o, t["revision"].(int64)); e != nil {
		return nil, e
	}
	name, category := field(t, "name"), field(t, "category_id")
	if _, ok := o["name"]; ok {
		name = strings.TrimSpace(field(o, "name"))
	}
	if _, ok := o["categoryId"]; ok {
		category = field(o, "categoryId")
	}
	if e = q.validateNodeTypeMeta(id, name, category); e != nil {
		return nil, e
	}
	if _, e = q.exec("update node_types set name=?,category_id=?,revision=revision+1 where id=?", name, category, id); e != nil {
		return nil, e
	}
	return success(), q.audit("node.type.metadata", "node-type", id, object{"categoryId": category})
}

func nodeDefinitionChange(o object, state string, builtin bool, rev int64) error {
	if builtin {
		return reject(403, "内置定义不可修改")
	}
	if e := nodeRevision(o, rev); e != nil {
		return e
	}
	if state != "DRAFT" && (len(o) != 2 || o["state"] != "DISABLED" && o["state"] != "PUBLISHED") {
		return reject(409, "已发布的定义不可变更，请创建新版本")
	}
	if _, has := o["id"]; has {
		return reject(400, "标识不可变更")
	}
	if _, has := o["version"]; has {
		return reject(400, "版本不可变更")
	}
	delete(o, "expectedRevision")
	return nil
}
func (q *request) nextNodeVersion(kind, id string, version int) error {
	table, key := "node_type_versions", "type_id"
	if kind == "capability" {
		table, key = "node_capabilities", "id"
	}
	var next int
	if err := q.row("select coalesce(max(version),0)+1 from "+table+" where "+key+"=?", id).Scan(&next); err != nil {
		return err
	}
	if version != next || version > 1000000 {
		return &problem{status: 409, message: "版本已存在或不连续", details: object{"nextVersion": next}}
	}
	return nil
}

func saveNodeCapability(q *request) (any, error) {
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	o, e := q.nodeBody("id", "version", "name", "state", "direction", "adapter", "permission", "batch", "fields", "result", "policy", "expectedRevision")
	if e != nil {
		return nil, e
	}
	create := q.Method == "POST"
	c := nodeCapability{Version: 1, State: "DRAFT", Fields: []nodeField{}, Result: []nodeField{}}
	if !create {
		id, v, err := nodeVersionPath(q)
		if err != nil {
			return nil, err
		}
		c, e = q.nodeCapability(id, v)
		if e != nil {
			return nil, e
		}
		if e = nodeDefinitionChange(o, c.State, c.Builtin, c.Revision); e != nil {
			return nil, e
		}
	}
	if _, ok := o["fields"]; ok {
		c.Fields = nil
	}
	if _, ok := o["result"]; ok {
		c.Result = nil
	}
	if raw, ok := o["policy"]; ok {
		if obj(raw) == nil {
			return nil, reject(400, "策略需为对象")
		}
		c.Policy = capabilityPolicy{}
	}
	if e = nodeDecode(o, &c); e != nil {
		return nil, e
	}
	c.Name = strings.TrimSpace(c.Name)
	if !validNodeKey(c.ID) || !validText(c.Name, 1, 100) || !slices.Contains([]string{"DRAFT", "PUBLISHED", "DISABLED"}, c.State) || create && c.State == "DISABLED" || c.Fields == nil || c.Result == nil {
		return nil, reject(400, "能力标识、名称、状态或结构无效")
	}
	if c.Adapter == "" {
		c.Adapter = "INSTANCE"
	}
	if e = c.validatePolicy(); e != nil {
		return nil, e
	}
	switch c.Direction {
	case "ACTION":
		if c.Adapter != "INSTANCE" && c.Adapter != "GATEWAY" || (c.Permission != "ADMIN" && c.Permission != "OPERATOR") {
			return nil, reject(400, "控制动作需指定执行角色，线路在实例上配置")
		}
	case "REPORT":
		if c.Adapter != "INSTANCE" && c.Adapter != "HTTPS" || c.Permission != "DEVICE" || c.Batch || len(c.Result) > 0 || len(c.Fields) == 0 {
			return nil, reject(400, "上报须使用设备身份，不能设置批量控制或动作结果")
		}
	default:
		return nil, reject(400, "未知能力方向")
	}
	if e = validateNodeFields(c.Fields, false); e != nil {
		return nil, e
	}
	if e = q.validateProperties(c); e != nil {
		return nil, e
	}
	if e = validateNodeFields(c.Result, false); e != nil {
		return nil, e
	}
	if create {
		if e = q.nextNodeVersion("capability", c.ID, c.Version); e != nil {
			return nil, e
		}
		_, e = q.exec(`insert into node_capabilities(id,version,name,state,direction,adapter,permission,batch,fields_json,result_json,policy_json)
         values(?,?,?,?,?,?,?,?,?,?,?)`, c.ID, c.Version, c.Name, c.State, c.Direction, c.Adapter, c.Permission, nodeBit(c.Batch), encode(c.Fields), encode(c.Result), encode(c.Policy))
	} else {
		_, e = q.exec(`update node_capabilities set name=?,state=?,direction=?,adapter=?,permission=?,batch=?,fields_json=?,result_json=?,policy_json=?,revision=revision+1 where id=? and version=?`,
			c.Name, c.State, c.Direction, c.Adapter, c.Permission, nodeBit(c.Batch), encode(c.Fields), encode(c.Result), encode(c.Policy), c.ID, c.Version)
	}
	if e != nil {
		return nil, e
	}
	c.Revision++
	return c, q.audit("node.capability.save", "node-capability", c.ID, object{"version": c.Version, "state": c.State, "revision": c.Revision})
}
