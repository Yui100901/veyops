package control

import (
	"slices"
	"strings"
)

func (q *request) validateNodeTemplate(t nodeTemplate) error {
	if !slices.Contains([]string{"DRAFT", "PUBLISHED", "DISABLED"}, t.State) || len(t.Defaults) > 64 || len(t.Summary) > 6 || t.Fields == nil || t.Defaults == nil || t.Summary == nil {
		return reject(400, "类型结构无效，最多 64 项能力、6 项摘要")
	}
	if e := validateNodeFields(t.Fields, true); e != nil {
		return e
	}
	seen := map[string]bool{}
	available := map[nodeSummaryField]bool{}
	for _, ref := range t.Defaults {
		if !validNodeKey(ref.ID) || ref.Version <= 0 || seen[ref.ID] {
			return reject(400, "默认能力重复或属于受保护类型")
		}
		seen[ref.ID] = true
		capability, err := q.nodeCapability(ref.ID, ref.Version)
		if err != nil {
			return err
		}
		if capability.Builtin || capability.State != "PUBLISHED" && t.State != "DISABLED" {
			return reject(400, "请选择已发布的自定义能力")
		}
		if capability.Direction == "REPORT" {
			for _, f := range capability.Fields {
				available[nodeSummaryField{ref.ID, f.Key}] = true
			}
		}
	}
	for _, summary := range t.Summary {
		if !available[summary] {
			return reject(400, "摘要字段须来自默认上报能力且不可重复")
		}
		delete(available, summary)
	}
	return nil
}

func saveNodeTemplate(q *request) (any, error) {
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	o, e := q.nodeBody("id", "version", "name", "categoryId", "state", "fields", "defaults", "summary", "expectedRevision")
	if e != nil {
		return nil, e
	}
	create := q.Method == "POST"
	t := nodeTemplate{Version: 1, State: "DRAFT", Fields: []nodeField{}, Defaults: []nodeCapabilityRef{}, Summary: []nodeSummaryField{}}
	if !create {
		id, v, err := nodeVersionPath(q)
		if err != nil {
			return nil, err
		}
		t, e = q.nodeTemplate(id, v)
		if e != nil {
			return nil, e
		}
		if e = nodeDefinitionChange(o, t.State, t.Builtin, t.Revision); e != nil {
			return nil, e
		}
	}
	if _, ok := o["fields"]; ok {
		t.Fields = nil
	}
	if _, ok := o["summary"]; ok {
		t.Summary = nil
	}
	if _, ok := o["defaults"]; ok {
		t.Defaults = nil
	}
	if e = nodeDecode(o, &t); e != nil {
		return nil, e
	}
	if !validNodeKey(t.ID) || create && t.State == "DISABLED" {
		return nil, reject(400, "类型标识保留或状态无效")
	}
	if create {
		if e = q.nextNodeVersion("type", t.ID, t.Version); e != nil {
			return nil, e
		}
	}
	if !create || t.Version > 1 {
		rows, err := q.rows("select name,category_id,revision from node_types where id=?", t.ID)
		if err != nil {
			return nil, err
		}
		if len(rows) != 1 {
			return nil, reject(404, "类型不存在")
		}
		if t.Name != "" && t.Name != rows[0]["name"] || t.CategoryID != "" && t.CategoryID != rows[0]["category_id"] {
			return nil, reject(409, "请在类型信息中单独更改名称或分类")
		}
		t.Name = field(rows[0], "name")
		t.CategoryID = field(rows[0], "category_id")
		t.TypeRevision = rows[0]["revision"].(int64)
	} else {
		t.Name = strings.TrimSpace(t.Name)
		if e = q.validateNodeTypeMeta(t.ID, t.Name, t.CategoryID); e != nil {
			return nil, e
		}
		if _, e = q.exec("insert into node_types(id,name,category_id) values(?,?,?)", t.ID, t.Name, t.CategoryID); e != nil {
			return nil, e
		}
		t.TypeRevision = 1
	}
	if e = q.validateNodeTemplate(t); e != nil {
		return nil, e
	}
	if create {
		_, e = q.exec("insert into node_type_versions(type_id,version,state,fields_json,summary_json) values(?,?,?,?,?)", t.ID, t.Version, t.State, encode(t.Fields), encode(t.Summary))
	} else {
		_, e = q.exec("update node_type_versions set state=?,fields_json=?,summary_json=?,revision=revision+1 where type_id=? and version=?", t.State, encode(t.Fields), encode(t.Summary), t.ID, t.Version)
		if e == nil {
			_, e = q.exec("delete from node_type_capabilities where type_id=? and type_version=?", t.ID, t.Version)
		}
	}
	if e != nil {
		return nil, e
	}
	for i, ref := range t.Defaults {
		if _, e = q.exec("insert into node_type_capabilities(type_id,type_version,capability_id,capability_version,position) values(?,?,?,?,?)", t.ID, t.Version, ref.ID, ref.Version, i); e != nil {
			return nil, e
		}
	}
	t.Revision++
	return t, q.audit("node.type.save", "node-type", t.ID, object{"version": t.Version, "state": t.State, "revision": t.Revision})
}
