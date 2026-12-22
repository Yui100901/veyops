package control

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (q *request) nodeUpgradePlan(n object, version int) (object, error) {
	t, err := q.nodeTemplate(field(n, "typeId"), version)
	if err != nil {
		return nil, err
	}
	if t.State != "PUBLISHED" || int64(version) <= n["typeVersion"].(int64) {
		return nil, reject(409, "请选择更高的已发布类型版本")
	}
	old, err := q.nodeTemplate(t.ID, int(n["typeVersion"].(int64)))
	if err != nil {
		return nil, err
	}
	previous := []nodeCapabilityRef{}
	for _, b := range n["bindings"].([]nodeBinding) {
		if b.Enabled {
			previous = append(previous, nodeCapabilityRef{b.ID, b.Version})
		}
	}
	out := object{"nodeId": n["id"], "revision": n["revision"], "fromVersion": n["typeVersion"], "toVersion": t.Version,
		"fieldsBefore": old.Fields, "fieldsAfter": t.Fields, "enabledBefore": previous, "defaultsBefore": old.Defaults, "defaultsAfter": t.Defaults, "templateRevision": t.Revision}
	out["upgradeHash"] = tokenHash(encode(out))
	return out, nil
}

func previewNodeUpgrade(q *request) (any, error) {
	o, e := q.nodeBody("typeVersion", "expectedRevision")
	if e != nil {
		return nil, e
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	n, e := q.nodeDetail(chi.URLParam(q.Request, "id"))
	if e != nil {
		return nil, e
	}
	if e = nodeRevision(o, n["revision"].(int64)); e != nil {
		return nil, e
	}
	return q.nodeUpgradePlan(n, nodeInt(o["typeVersion"]))
}

func nodeTags(raw any) ([]string, error) {
	var tags []string
	if nodeDecode(raw, &tags) != nil || len(tags) > 20 {
		return nil, reject(400, "标签无效")
	}
	for _, s := range tags {
		if !validText(strings.TrimSpace(s), 1, 64) {
			return nil, reject(400, "标签不能为空或超过 64 个字符")
		}
	}
	return distinct(tags), nil
}

func (q *request) saveNodeCredentialRefs(id string, fields []nodeField, values object) error {
	if _, err := q.exec("delete from node_credential_refs where node_id=?", id); err != nil {
		return err
	}
	for _, f := range fields {
		credential, ok := values[f.Key]
		if !ok || f.Type != "credential" {
			continue
		}
		res, err := q.exec(`insert into node_credential_refs(node_id,field_key,credential_id)
            select ?,?,id from credentials where id=? and status='ACTIVE' and type in ('API_KEY','API_SECRET','CUSTOM_SECRET','USERNAME_PASSWORD')`, id, f.Key, credential)
		if err != nil {
			return err
		}
		if count, _ := res.RowsAffected(); count != 1 {
			return nodeFieldError(f.Key, "请选择可用的设备凭据")
		}
	}
	return nil
}

func (q *request) saveNodeServer(current, o object, name, desc string, tags []string, state string) (string, error) {
	id := field(current, "id")
	prev := obj(current["server"])
	info := object{}
	if v, has := o["server"]; has {
		values, ok := v.(object)
		if !ok {
			return "", reject(400, "服务器接入参数无效")
		}
		for k := range values {
			if !slices.Contains([]string{"host", "port", "username", "credentialId", "hostKeyFingerprint", "hostKeyAcceptanceToken", "dockerSocketPath"}, k) {
				return "", reject(400, "未知服务器属性")
			}
		}
		info = values
	}
	if id != "" && current["state"] == "PAUSED" && state == "ACTIVE" {
		if _, err := q.exec("update servers set is_active=1,updated_at=? where id=?", now(), id); err != nil {
			return "", err
		}
	}
	if id == "" || len(info) > 0 {
		if id != "" && state == "PAUSED" && current["state"] == "PAUSED" {
			return "", reject(409, "请恢复服务器后再修改 SSH 连接")
		}
		input := selectFields(prev, "host", "port", "username", "credentialId", "dockerSocketPath")
		if port, ok := input["port"].(int64); ok {
			input["port"] = float64(port)
		}
		maps.Copy(input, info)
		input["name"] = name
		input["description"] = desc
		raw := make([]any, len(tags))
		for i, tag := range tags {
			raw[i] = tag
		}
		input["tags"] = raw
		saved, err := q.api.saveServerInput(q, input)
		if err != nil {
			return "", err
		}
		id = field(obj(saved), "id")
	} else if o["name"] != nil || o["tags"] != nil || o["description"] != nil {
		// A label-only edit must work even on a historical host awaiting
		// credential renewal. It cannot change any connection attribute.
		if _, err := q.exec("update servers set name=?,tags_json=?,description=?,updated_at=? where id=?", name, encode(tags), desc, max(now(), prev["updatedAt"].(int64)+1), id); err != nil {
			return "", err
		}
	}
	if state == "PAUSED" && current["state"] != "PAUSED" {
		// Legacy host-only consumers already deny is_active=0. The registry
		// differentiates pause from removal and retains the entire membership.
		if _, err := q.exec("update servers set is_active=0,updated_at=? where id=?", now(), id); err != nil {
			return "", err
		}
	}
	if state == "PAUSED" || id != "" && current["state"] == state {
		if _, err := q.exec("update nodes set state=?,revision=case when revision=? then revision+1 else revision end,updated_at=? where id=?", state, current["revision"], now(), id); err != nil {
			return "", err
		}
	}
	return id, nil
}

func saveNode(q *request) (any, error) {
	o, e := q.nodeBody("name", "description", "tags", "typeId", "typeVersion", "properties", "server", "bindings", "state", "expectedRevision", "upgradeHash")
	if e != nil {
		return nil, e
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	id := chi.URLParam(q.Request, "id")
	create := id == ""
	current := object{}
	if !create {
		current, e = q.nodeDetail(id)
		if e != nil {
			return nil, e
		}
		if current["state"] == "REMOVED" {
			return nil, reject(409, "已移除节点不可修改")
		}
		if e = nodeRevision(o, current["revision"].(int64)); e != nil {
			return nil, e
		}
		if o["typeId"] != nil && current["typeId"] != o["typeId"] {
			return nil, reject(400, "节点类型不可更换")
		}
	}
	typeID := field(o, "typeId")
	if !create {
		typeID = field(current, "typeId")
	}
	v := nodeInt(o["typeVersion"])
	if !create && o["typeVersion"] == nil {
		v = int(current["typeVersion"].(int64))
	}
	t, e := q.nodeTemplate(typeID, v)
	if e != nil {
		return nil, e
	}
	upgrade := !create && int64(v) != current["typeVersion"]
	if (create || upgrade) && t.State != "PUBLISHED" {
		return nil, reject(409, "仅已发布的类型版本允许接入或升级")
	}
	if upgrade {
		plan, err := q.nodeUpgradePlan(current, v)
		if err != nil {
			return nil, err
		}
		if plan["upgradeHash"] != o["upgradeHash"] {
			return nil, reject(409, "请先核对版本变化并重新确认")
		}
	}
	merged := maps.Clone(current)
	maps.Copy(merged, o)
	name, desc, state := strings.TrimSpace(field(merged, "name")), field(merged, "description"), field(merged, "state")
	if create && o["state"] == nil {
		state = "ACTIVE"
	}
	if !validText(name, 1, 100) || !validText(desc, 0, 2000) || merged["description"] != nil && merged["description"] != desc || state != "PAUSED" && state != "ACTIVE" {
		return nil, reject(400, "节点名称、说明或管理状态无效")
	}
	tags := []string{}
	if merged["tags"] != nil {
		tags, e = nodeTags(merged["tags"])
		if e != nil {
			return nil, e
		}
	}
	properties := object{}
	if raw, ok := merged["properties"]; ok {
		if _, ok := raw.(object); !ok {
			return nil, reject(400, "接入属性须为对象")
		}
		properties = obj(raw)
	}
	properties, e = nodeValues(t.Fields, properties, true)
	if e != nil {
		return nil, e
	}
	if typeID == "server" {
		if !q.api.Plan.Has("servers") {
			return nil, reject(409, "服务器接入模块未启用")
		}
		id, e = q.saveNodeServer(current, o, name, desc, tags, state)
		if e != nil {
			return nil, e
		}
	} else {
		if o["server"] != nil {
			return nil, reject(400, "非服务器节点不接受 SSH 参数")
		}
		if create {
			id = uuid.NewString()
			_, e = q.exec(`insert into nodes(id,type_id,type_version,name,description,tags_json,state,properties_json,created_at,updated_at)
                values(?,?,?,?,?,?,?,?,?,?)`, id, typeID, v, name, desc, encode(tags), state, encode(properties), now(), now())
		} else {
			_, e = q.exec(`update nodes set type_version=?,name=?,description=?,tags_json=?,properties_json=?,state=?,revision=revision+1,updated_at=? where id=?`, v, name, desc, encode(tags), encode(properties), state, now(), id)
		}
		if e != nil {
			return nil, e
		}
		if create || upgrade || o["properties"] != nil {
			if e = q.saveNodeCredentialRefs(id, t.Fields, properties); e != nil {
				return nil, e
			}
		}
	}
	if e = q.applyNodeBindings(id, t, o["bindings"], create || upgrade); e != nil {
		return nil, e
	}
	n, e := q.nodeDetail(id)
	if e != nil {
		return nil, e
	}
	action := "node.update"
	switch {
	case create:
		action = "node.create"
	case upgrade:
		action = "node.upgrade"
	case state != current["state"] && state == "PAUSED":
		action = "node.pause"
	case state != current["state"]:
		action = "node.resume"
	}
	return n, q.audit(action, "node", id, object{"typeId": typeID, "typeVersion": v, "state": state, "revision": n["revision"], "bindingsChanged": o["bindings"] != nil})
}

func (q *request) checkServerRemoval(id string) error {
	refs, e := q.rows(`select distinct t.id,t.name,'TASK' as kind from task_targets x join tasks t on t.id=x.task_id where x.server_id=?
      and t.status in ('PENDING','QUEUED','RUNNING','WAITING','CANCEL_REQUESTED') limit 20`, id)
	if e != nil {
		return e
	}
	if len(refs) > 0 {
		return &problem{status: 409, message: "节点仍有未结束任务", references: refs}
	}
	return nil
}

func removeNode(q *request) (any, error) {
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	id := chi.URLParam(q.Request, "id")
	n, e := q.nodeDetail(id)
	if e != nil {
		return nil, e
	}
	if n["state"] == "REMOVED" {
		return nil, reject(404, "节点已移除")
	}
	rev, err := strconv.ParseInt(q.URL.Query().Get("expectedRevision"), 10, 64)
	if err != nil || rev != n["revision"] {
		return nil, reject(409, "请重新核对节点修订后移除")
	}
	if n["typeId"] == "server" {
		if _, e = q.removeReferenced("SERVER", id); e != nil {
			return nil, e
		}
	} else {
		if e = q.detachNodeGroups(id); e != nil {
			return nil, e
		}
		if _, e = q.exec("update nodes set state='REMOVED',revision=revision+1,updated_at=? where id=?", now(), id); e != nil {
			return nil, e
		}
		if _, e = q.exec("delete from node_identities where node_id=?", id); e != nil {
			return nil, e
		}
		if _, e = q.exec("delete from node_gateway_devices where node_id=?", id); e != nil {
			return nil, e
		}
		if _, e = q.exec("delete from node_credential_refs where node_id=?", id); e != nil {
			return nil, e
		}
	}
	return success(), q.audit("node.remove", "node", id, object{"previousRevision": rev, "typeId": n["typeId"]})
}
