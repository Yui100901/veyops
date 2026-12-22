package control

import (
	"slices"

	"github.com/go-chi/chi/v5"
)

func (q *request) routeSpec(id string, c nodeCapability, s routeSpec) (channelRoute, error) {
	var r channelRoute
	if !gatewayExternalID.MatchString(s.External) || s.Endpoint == "" {
		return r, reject(400, "请选择端点和有效设备编号")
	}
	var err error
	if s.Fields, err = s.fieldMap(c); err != nil {
		return r, err
	}
	rows, err := q.rows(`select e.protocol,e.revision,e.config_json,k.nonce from node_endpoints e left join credentials k on k.id=e.credential_id
 where e.id=? and e.status='ACTIVE' and (e.credential_id is null or k.status='ACTIVE' and k.nonce<>'')`, s.Endpoint)
	if err != nil {
		return r, err
	}
	if len(rows) != 1 {
		return r, reject(409, "端点缺失、停用或凭据无效")
	}
	protocol := field(rows[0], "protocol")
	if protocol == "WSS" {
		cfg := socketPolicy(field(rows[0], "config_json"))
		if cfg.External != s.External || !slices.Contains(cfg.Purposes, s.Purpose) {
			return r, reject(409, "设备编号或用途与 WSS 接入授权不符")
		}
	}
	p, ok := q.api.protocol(protocol)
	if !ok || !slices.Contains(p.Purposes, s.Purpose) {
		return r, reject(409, "该端点没有启用此用途的适配器")
	}
	var used int
	err = q.row("select count(*) from node_channel_routes where endpoint_id=? and external_id=? and node_id<>?", s.Endpoint, s.External, id).Scan(&used)
	if err != nil {
		return r, err
	}
	if used > 0 {
		return r, reject(409, "该端点上的设备编号已分配给其他节点")
	}
	return channelRoute{routeSpec: s, Version: c.Version, Protocol: protocol, Enabled: true, EndpointRevision: rows[0]["revision"].(int64), nonce: field(rows[0], "nonce")}, nil
}

func (q *request) configureChannels() (any, error) {
	if err := q.graphLock(); err != nil {
		return nil, err
	}
	o, err := q.nodeBody("id", "version", "routes", "legacy", "expectedRevision", "stamp")
	if err != nil {
		return nil, err
	}
	id := chi.URLParam(q.Request, "id")
	var rev int64
	row, err := q.rows("select revision from nodes where state<>'REMOVED' and id=?", id)
	if err != nil {
		return nil, err
	}
	if len(row) == 0 {
		return nil, reject(404, "节点不存在")
	}
	rev = row[0]["revision"].(int64)
	if err = nodeRevision(o, rev); err != nil {
		return nil, err
	}
	bindings, err := q.effectiveNodeBindings([]string{id})
	if err != nil {
		return nil, err
	}
	b, ok := findNodeBinding(bindings[id], field(o, "id"), nodeInt(o["version"]))
	if !ok || b.Builtin || !b.Enabled || b.State != "PUBLISHED" {
		return nil, reject(400, "请选择节点上已启用的非内置能力版本")
	}
	legacy := o["legacy"] == true
	expected := routePurposes(b.nodeCapability)
	var specs []routeSpec
	if err = nodeDecode(o["routes"], &specs); err != nil {
		return nil, err
	}
	if legacy && len(specs) != 0 || !legacy && len(specs) != len(expected) {
		return nil, reject(400, "需为各用途分别指定唯一线路")
	}
	routes := []channelRoute{}
	changes := []string{}
	if !legacy {
		for _, purpose := range expected {
			i := slices.IndexFunc(specs, func(s routeSpec) bool { return s.Purpose == purpose })
			if i < 0 {
				return nil, reject(400, "用途不匹配或重复下发")
			}
			r, e := q.routeSpec(id, b.nodeCapability, specs[i])
			if e != nil {
				return nil, e
			}
			r.Revision = rev + 1
			routes = append(routes, r)
			changes = append(changes, r.nonce)
		}
	} else if !q.api.Plan.Has("https") || len(b.routes) == 0 {
		return nil, reject(409, "无法恢复原 HTTPS 线路")
	}
	var pending, active, identities int
	if err = q.row(`select count(*) from node_action_targets where node_id=? and capability_id=? and status='PENDING'`, id, b.ID).Scan(&pending); err != nil {
		return nil, err
	}
	if err = q.row(`select count(*) from node_action_targets where node_id=? and capability_id=? and status in ('DISPATCHING','ACCEPTED')`, id, b.ID).Scan(&active); err != nil {
		return nil, err
	}
	if active != 0 {
		return nil, reject(409, "有已发操作等待回执，暂不能切换")
	}
	if err = q.row(`select count(*) from node_identities where node_id=? and capability_id=? and status='ACTIVE'`, id, b.ID).Scan(&identities); err != nil {
		return nil, err
	}
	summary := object{"nodeId": id, "id": b.ID, "version": b.Version, "revision": rev, "legacy": legacy, "routes": routes, "revokedIdentities": identities, "blockedTargets": pending}
	stamp := tokenHash(encode([]any{q.user.ID, summary, b.routes, b.BindingRevision, b.Revision, changes}))
	if q.Method == "POST" {
		summary["stamp"] = stamp
		return summary, nil
	}
	if o["stamp"] != stamp {
		return nil, reject(409, "接入配置或影响范围已变化，请重新预览")
	}
	if _, err = q.exec("delete from node_channel_routes where node_id=? and capability_id=?", id, b.ID); err != nil {
		return nil, err
	}
	for _, r := range routes {
		if _, err = q.exec(`insert into node_channel_routes(node_id,capability_id,capability_version,purpose,endpoint_id,external_id,fields_json,revision) values(?,?,?,?,?,?,?,?)`, id, b.ID, b.Version, r.Purpose, r.Endpoint, r.External, encode(r.Fields), r.Revision); err != nil {
			return nil, err
		}
	}
	if _, err = q.exec("update node_identities set status='DISABLED',digest=null,revision=revision+1,updated_at=? where node_id=? and capability_id=? and status='ACTIVE'", now(), id, b.ID); err != nil {
		return nil, err
	}
	if _, err = q.exec("update nodes set revision=revision+1,updated_at=? where id=?", now(), id); err != nil {
		return nil, err
	}
	if err = q.audit("node.routes.save", "node", id, summary); err != nil {
		return nil, err
	}
	return q.getChannels()
}
