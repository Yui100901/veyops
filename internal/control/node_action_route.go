package control

import (
	"encoding/json"

	"github.com/Yui100901/veyops/internal/device"
)

func (q *request) freezeOperation(operation string, identity nodeActionIdentity, p nodeActionPlan) error {
	links := identity.Routes
	if len(links) != 2 {
		return reject(409, "下发及回执线路未确认")
	}
	d, r := links[0], links[1]
	origin := object{"kind": p.Source.Kind, "id": p.Source.ID, "source": "MANUAL"}
	if p.Source.Flow != nil {
		origin["flow"] = p.Source.Flow
	}
	if p.Permit != nil {
		origin["projectId"] = p.Permit.Project
		origin["source"] = p.Permit.Source
		origin["ruleId"] = p.Permit.Rule
		origin["entryId"] = p.Permit.Entry
	}
	_, err := q.exec(`insert into node_operation_routes(operation_id,protocol,endpoint_id,endpoint_revision,external_id,route_revision,dispatch_json,
 receipt_protocol,receipt_endpoint_id,receipt_external_id,receipt_endpoint_revision,receipt_revision,receipt_json,origin_json)
 values(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, operation, d.Protocol, d.Endpoint, d.EndpointRevision, d.External, d.Revision, encode(d),
		r.Protocol, r.Endpoint, r.External, r.EndpointRevision, r.Revision, encode(r), encode(origin))
	return err
}

func (q *request) buildDevicePacket(d *nodeDispatch, w nodeWork, operation, id string, b nodeBinding, r object, identity nodeActionIdentity) error {
	args, err := nodeValues(b.Fields, w.args, false)
	if err != nil {
		return err
	}
	ref := w.action.Capability
	if len(identity.Routes) != 2 {
		return reject(409, "接入线路无效")
	}
	route := identity.Routes[0]
	var values map[string]string
	if route.Protocol == "GATEWAY" {
		op := gatewayOperation{nodeCapabilityRef: ref, Operation: field(r, "operation")}
		if json.Unmarshal([]byte(field(r, "parameters_json")), &op.Parameters) != nil || op.validate(b.nodeCapability) != nil {
			return reject(409, "不允许的网关操作")
		}
		key, _, err := q.gatewayKey(field(r, "credential_id"))
		if err != nil {
			return err
		}
		d.connection = gatewayConnection{field(r, "origin"), field(r, "address"), key}
		values = op.Parameters
	} else {
		if r["protocol"] != route.Protocol || r["dispatch_json"] != encode(route) || r["receipt_json"] != encode(identity.Routes[1]) {
			return reject(409, "冻结线路与当前绑定不一致")
		}
		adapter, ok := q.api.protocol(route.Protocol)
		if !ok || adapter.Send == nil {
			return reject(409, "线路未就绪")
		}
		d.send = adapter.Send
		values = route.Fields
	}
	mapped := object{}
	for k, v := range args {
		name := values[k]
		if name == "" {
			return reject(409, "字段未绑定")
		}
		mapped[name] = v
	}
	packet := object{"operationId": operation, "capability": object{"key": ref.ID, "version": ref.Version}, "parameters": mapped}
	if route.Protocol == "GATEWAY" {
		packet["nodeId"] = id
		packet["gatewayId"] = identity.Gateway
		packet["externalId"] = identity.External
		packet["operation"] = r["operation"]
	} else {
		packet["type"] = "COMMAND"
		packet["messageId"] = operation
		packet["externalId"] = route.External
		packet["deadlineAt"] = d.deadline
	}
	d.packet = []byte(encode(packet))
	if len(d.packet) > gatewayPacketLimit {
		return reject(413, "设备请求过大")
	}
	d.command = device.Command{Capability: ref.ID, Version: ref.Version, RouteRevision: route.Revision, Endpoint: route.Endpoint, External: route.External, Revision: route.EndpointRevision, Deadline: d.deadline, Packet: d.packet, OperationID: operation, CredentialVersion: route.nonce}
	return q.nodeRate("actions/"+route.Endpoint, 240)
}
