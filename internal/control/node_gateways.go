package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type gatewayOperation struct {
	nodeCapabilityRef
	Operation  string            `json:"operation"`
	Parameters map[string]string `json:"parameters"`
}

func (a *API) nodeGatewayRoutes(r chi.Router) {
	a.route(r, "GET", "node-gateways", 200, admin, readSnapshot(admin, func(q *request) (any, error) { return q.nodeGateways("") }))
	a.route(r, "POST", "node-gateways", 201, admin, saveNodeGateway)
	a.route(r, "PATCH", "node-gateways/{id}", 200, admin, saveNodeGateway)
	a.direct(r, "POST", "node-gateways/{id}/test", 200, admin, testNodeGateway)
	a.route(r, "GET", "nodes/{id}/access", 200, admin, readSnapshot(admin, func(q *request) (any, error) { return q.nodeAccess(chi.URLParam(q.Request, "id")) }))
	a.route(r, "POST", "nodes/{id}/gateway", 200, admin, bindNodeGateway)
	a.route(r, "POST", "nodes/{id}/identities", 200, admin, changeNodeIdentity)
}

func (q *request) nodeGateways(id string) ([]object, error) {
	where := ""
	var args []any
	if id != "" {
		where = " where g.id=?"
		args = append(args, id)
	}
	gateways, err := q.rows(`select g.id,g.name,g.origin,g.address,g.credential_id as "credentialId",c.name as "credentialName",c.status as "credentialStatus",g.status,g.revision,
 (select count(*) from node_gateway_devices d where d.gateway_id=g.id) as "deviceCount"
 from node_gateways g join credentials c on c.id=g.credential_id`+where+" order by g.name,g.id", args...)
	if err != nil {
		return nil, err
	}
	entries, err := q.rows(`select g.id,b.capability_id,b.capability_version,b.operation,b.parameters_json from node_gateways g join node_gateway_operations b on b.gateway_id=g.id`+where+" order by g.id,b.capability_id,b.capability_version", args...)
	if err != nil {
		return nil, err
	}
	routes := map[string][]gatewayOperation{}
	for _, e := range entries {
		var p map[string]string
		if err = json.Unmarshal([]byte(field(e, "parameters_json")), &p); err != nil {
			return nil, err
		}
		gateway := field(e, "id")
		routes[gateway] = append(routes[gateway], gatewayOperation{nodeCapabilityRef{field(e, "capability_id"), int(e["capability_version"].(int64))}, field(e, "operation"), p})
	}
	for _, g := range gateways {
		g["operations"] = append([]gatewayOperation{}, routes[field(g, "id")]...)
	}
	return gateways, nil
}

var gatewayReserved = regexp.MustCompile(`(?i)^(url|uri|origin|host|address|port|endpoint|callback|command|script|shell|args|operation|operationId|credential(Id)?|auth(orization)?|token|secret|password|api_?key|constructor|prototype)$`)

// Mapping is a total, one-to-one rename of a published set of fields.
// No expressions, destinations, authentication or templates are accepted.
func (op gatewayOperation) validate(c nodeCapability) error {
	if c.Builtin || c.Direction != "ACTION" || c.State != "PUBLISHED" || !validNodeKey(op.Operation) || gatewayReserved.MatchString(op.Operation) || op.Parameters == nil || len(op.Parameters) != len(c.Fields) {
		return reject(400, "请选择已发布的网关动作并完整映射参数")
	}
	seen := map[string]bool{}
	for _, f := range c.Fields {
		name := op.Parameters[f.Key]
		if !nodeFieldKey.MatchString(name) || gatewayReserved.MatchString(name) || gatewayReserved.MatchString(f.Key) || seen[strings.ToLower(name)] {
			return reject(400, "参数名重复、保留或不符合网关协议")
		}
		seen[strings.ToLower(name)] = true
	}
	return nil
}

func saveNodeGateway(q *request) (any, error) {
	o, err := q.nodeBody("name", "origin", "address", "credentialId", "operations", "status", "expectedRevision")
	if err != nil {
		return nil, err
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	id := chi.URLParam(q.Request, "id")
	create := id == ""
	var original object
	if create {
		id = uuid.NewString()
		if _, ok := o["status"]; !ok {
			o["status"] = "ACTIVE"
		}
	} else {
		rows, e := q.nodeGateways(id)
		if e != nil {
			return nil, e
		}
		if len(rows) == 0 {
			return nil, reject(404, "网关不存在")
		}
		original = rows[0]
		if err = nodeRevision(o, original["revision"].(int64)); err != nil {
			return nil, err
		}
		for _, key := range []string{"name", "origin", "address", "credentialId", "status"} {
			if _, ok := o[key]; !ok {
				o[key] = original[key]
			}
		}
	}
	name, origin, address := strings.TrimSpace(field(o, "name")), field(o, "origin"), field(o, "address")
	key, status := field(o, "credentialId"), field(o, "status")
	if !validText(name, 1, 100) || key == "" || status != "ACTIVE" && status != "DISABLED" {
		return nil, reject(400, "请检查网关名称、凭据和启用状态")
	}
	if _, _, err = gatewayEndpoint(origin, address); err != nil {
		return nil, err
	}
	var used int
	if err = q.row("select count(*) from node_gateways where name=? and id<>?", name, id).Scan(&used); err != nil {
		return nil, err
	}
	if used != 0 {
		return nil, reject(409, "网关名称已存在")
	}
	if err = q.checkSocketKey(key); err != nil {
		return nil, err
	}
	if create || key != original["credentialId"] || status == "ACTIVE" {
		if _, _, err = q.gatewayKey(key); err != nil {
			return nil, err
		}
	}
	var routes []gatewayOperation
	if _, ok := o["operations"]; create || ok {
		if nodeDecode(o["operations"], &routes) != nil || len(routes) > 64 || len(routes) == 0 {
			return nil, reject(400, "请配置 1–64 项允许的操作")
		}
		seen := map[nodeCapabilityRef]bool{}
		for _, op := range routes {
			if seen[op.nodeCapabilityRef] {
				return nil, reject(400, "不能重复映射同一能力版本")
			}
			seen[op.nodeCapabilityRef] = true
			c, e := q.nodeCapability(op.ID, op.Version)
			if e != nil {
				return nil, e
			}
			if e = op.validate(c); e != nil {
				return nil, e
			}
		}
	}
	action := "node.gateway.create"
	if create {
		_, err = q.exec(`insert into node_gateways(id,name,origin,address,credential_id,status,created_at,updated_at) values(?,?,?,?,?,?,?,?)`, id, name, origin, address, key, status, now(), now())
	} else {
		action = "node.gateway.update"
		_, err = q.exec(`update node_gateways set name=?,origin=?,address=?,credential_id=?,status=?,updated_at=?,revision=revision+1 where id=?`, name, origin, address, key, status, now(), id)
		if err == nil && routes != nil {
			_, err = q.exec("delete from node_gateway_operations where gateway_id=?", id)
		}
		if err == nil && (status == "DISABLED" || address != original["address"] || origin != original["origin"] || key != original["credentialId"] || routes != nil && encode(routes) != encode(original["operations"])) {
			if _, err = q.exec("update nodes set revision=revision+1,updated_at=? where id in (select node_id from node_gateway_devices where gateway_id=?)", now(), id); err != nil {
				return nil, err
			}
			// Never carry the old gateway's receipt tokens across a change in trust.
			_, err = q.exec(`update node_identities set digest=null,status='DISABLED',revision=revision+1,updated_at=? where purpose='RECEIPT' and status='ACTIVE' and node_id in(select node_id from node_gateway_devices where gateway_id=?)`, now(), id)
		}
	}
	if err != nil {
		return nil, err
	}
	for _, op := range routes {
		if _, err = q.exec("insert into node_gateway_operations(gateway_id,capability_id,capability_version,operation,parameters_json) values(?,?,?,?,?)", id, op.ID, op.Version, op.Operation, encode(op.Parameters)); err != nil {
			return nil, err
		}
	}
	rows, e := q.nodeGateways(id)
	if e != nil {
		return nil, e
	}
	return rows[0], q.audit(action, "node-gateway", id, object{"revision": rows[0]["revision"], "status": status})
}

func (q *request) nodeAccess(id string) (object, error) {
	var revision int64
	err := q.row("select revision from nodes where id=? and server_id is null and state<>'REMOVED'", id).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "设备节点不存在")
	}
	if err != nil {
		return nil, err
	}
	devices, err := q.rows(`select d.gateway_id as "gatewayId",d.external_id as "externalId",d.revision,g.revision as "gatewayRevision" from node_gateway_devices d join node_gateways g on d.gateway_id=g.id where d.node_id=?`, id)
	if err != nil {
		return nil, err
	}
	identities, err := q.rows(`select capability_id as id,capability_version as version,purpose,status,revision,updated_at as "updatedAt" from node_identities where node_id=? order by capability_id`, id)
	if err != nil {
		return nil, err
	}
	view := object{"nodeId": id, "revision": revision, "identities": identities}
	if len(devices) > 0 {
		view["device"] = devices[0]
	}
	return view, nil
}

func (q *request) editNodeAccess(o object) (string, error) {
	if err := q.graphLock(); err != nil {
		return "", err
	}
	id := chi.URLParam(q.Request, "id")
	view, err := q.nodeAccess(id)
	if err != nil {
		return "", err
	}
	if err = nodeRevision(o, view["revision"].(int64)); err != nil {
		return "", err
	}
	_, err = q.exec("update nodes set revision=revision+1,updated_at=? where id=?", now(), id)
	return id, err
}

var gatewayExternalID = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,95}$")

func bindNodeGateway(q *request) (any, error) {
	o, err := q.nodeBody("gatewayId", "externalId", "expectedRevision", "detach")
	if err != nil {
		return nil, err
	}
	id, err := q.editNodeAccess(o)
	if err != nil {
		return nil, err
	}
	gateway, external := field(o, "gatewayId"), field(o, "externalId")
	if o["detach"] == true && gateway == "" && external == "" {
		_, err = q.exec("delete from node_gateway_devices where node_id=?", id)
	} else {
		if o["detach"] != nil || gateway == "" || !gatewayExternalID.MatchString(external) {
			return nil, reject(400, "请选择网关并填写有效设备编号")
		}
		var ok, used int
		if err = q.row(`select count(*) from node_gateways g join credentials c on c.id=g.credential_id and c.status='ACTIVE' where g.id=? and g.status='ACTIVE' and
  exists(select 1 from node_gateway_operations op join node_bindings b on b.capability_id=op.capability_id and b.capability_version=op.capability_version join node_capabilities cap on cap.id=op.capability_id and cap.version=op.capability_version where op.gateway_id=g.id and b.node_id=? and b.enabled=1 and cap.state='PUBLISHED')`, gateway, id).Scan(&ok); err != nil {
			return nil, err
		}
		if ok == 0 {
			return nil, reject(409, "网关停用或没有匹配的操作")
		}
		if err = q.row("select count(*) from node_gateway_devices where gateway_id=? and external_id=? and node_id<>?", gateway, external, id).Scan(&used); err != nil {
			return nil, err
		}
		if used != 0 {
			return nil, reject(409, "此设备编号已在该网关使用")
		}
		_, err = q.exec(`insert into node_gateway_devices(node_id,gateway_id,external_id) values(?,?,?) on conflict(node_id) do update set gateway_id=excluded.gateway_id,external_id=excluded.external_id,revision=node_gateway_devices.revision+1`, id, gateway, external)
	}
	if err != nil {
		return nil, err
	}
	if _, err = q.exec("update node_identities set digest=null,status='DISABLED',revision=revision+1,updated_at=? where node_id=? and purpose='RECEIPT' and status='ACTIVE'", now(), id); err != nil {
		return nil, err
	}
	if err = q.audit("node.gateway.bind", "node", id, object{"gatewayId": gateway}); err != nil {
		return nil, err
	}
	return q.nodeAccess(id)
}
