package control

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/device"
)

// All identity and origin fields come from authenticated connections and
// server-side lookups. Packet fields can narrow a binding, never expand it.
type deviceMessage struct {
	Node, Message, Kind, Operation string
	Ref                            nodeCapabilityRef
	Source                         device.Source
	Observed, Received             int64
	Origin                         string
}

func sensitiveDeviceValues(data object, key string) bool {
	for k, v := range data {
		s, ok := v.(string)
		if ok && (secretMeta.MatchString(k) || nodeSecret.MatchString(s) || secretAssignment.MatchString(s) || key != "" && strings.Contains(s, key)) {
			return true
		}
	}
	return false
}

func (q *request) saveMessage(m deviceMessage, digest, disposition string) error {
	if m.Origin == "" {
		m.Origin = encode(object{"source": "DEVICE", "nodeId": m.Node})
	}
	_, err := q.exec(`insert into node_message_records(node_id,message_id,kind,capability_id,capability_version,protocol,endpoint_id,external_id,
 observed_at,received_at,operation_id,origin_json,retained,historical,digest,disposition)
 values(?,?,?,?,?,?,?,?,?,?,nullif(?,''),?,?,?,?,?)`, m.Node, m.Message, m.Kind, m.Ref.ID, m.Ref.Version, m.Source.Protocol, m.Source.Endpoint, m.Source.External,
		m.Observed, m.Received, m.Operation, m.Origin, nodeBit(m.Source.Retained), nodeBit(m.Source.Historical), digest, disposition)
	return err
}

func (a *API) ingest(ctx context.Context, src device.Source, raw []byte) (object, error) {
	defer a.Plan.Admit()()
	if len(raw) > gatewayPacketLimit {
		return nil, reject(413, "设备消息过大")
	}
	if !utf8.Valid(raw) {
		return nil, reject(400, "设备消息编码有误")
	}
	q := a.recoveryRequest(ctx)
	q.raw = raw
	v, e := q.jobTransaction(func() (any, error) { return q.receiveFrame(src) })
	if e != nil {
		return nil, e
	}
	result := obj(v)
	if result["disposition"] == "CONFLICT" {
		return nil, actionConflict("RECEIPT_CONFLICT", "回执与已有结果不同，已保留证据", nil)
	}
	return result, nil
}

func (q *request) messageRoute(m *deviceMessage, purpose string) (channelRoute, string, error) {
	src, ref := m.Source, m.Ref
	denied := reject(403, "设备身份、能力或来源无效")
	var zero channelRoute
	p, ok := q.api.protocol(src.Protocol)
	if purpose == "RECEIPT" && q.api.Plan.Draining(p.Module) {
		ok = true
	}
	if !ok || !p.Allows(purpose) || slices.Contains([]string{"HTTPS", "GATEWAY", "SSH"}, src.Protocol) {
		return zero, "", denied
	}
	// Lock the rows defining the source until its event has been committed.
	// Concurrent send/receive can share a route. Writers that revoke a route
	// must serialize with all accepted messages.
	query := `select r.node_id from node_channel_routes r
 join node_endpoints e on r.endpoint_id=e.id
 join nodes n on n.id=r.node_id
 join node_bindings b on b.node_id=n.id and b.capability_id=r.capability_id and b.capability_version=r.capability_version
 join node_capabilities c on c.id=r.capability_id and c.version=r.capability_version
 where e.id=? and e.protocol=? and e.status='ACTIVE' and e.revision=? and r.external_id=? and r.purpose=?
 and r.capability_id=? and r.capability_version=? and n.state='ACTIVE' and b.enabled=1 and c.state='PUBLISHED' and c.builtin=0`
	if q.api.Database.Dialect == "postgres" {
		query += " for share of r,e,n,b,c"
	}
	rows, e := q.rows(query, src.Endpoint, src.Protocol, src.Revision, src.External, purpose, ref.ID, ref.Version)
	if e != nil {
		return zero, "", e
	}
	if len(rows) != 1 {
		return zero, "", denied
	}
	m.Node = field(rows[0], "node_id")
	routes, e := q.channelRoutes([]string{m.Node})
	if e != nil {
		return zero, "", e
	}
	for _, r := range routes[m.Node][ref.ID] {
		if r.Purpose != purpose {
			continue
		}
		src.Capability, src.Version, src.Purpose, src.RouteRevision = ref.ID, ref.Version, purpose, r.Revision
		if !r.Enabled || r.nonce != src.CredentialVersion || p.Verify != nil && !p.Verify(src) {
			return zero, "", denied
		}
		var key string
		if r.credential != "" {
			key, _, e = q.gatewayKey(r.credential)
			if e != nil {
				return zero, "", denied
			}
		}
		return r, key, q.nodeRate(purpose+"/"+m.Node+"/"+ref.ID, 120)
	}
	return zero, "", denied
}

func (r channelRoute) inbound(value any) (object, error) {
	data, ok := value.(object)
	if !ok {
		return nil, reject(400, "设备数据必须是对象")
	}
	out := object{}
	for name, ext := range r.Fields {
		if v, found := data[ext]; found {
			out[name] = v
		}
	}
	if len(out) != len(data) {
		return nil, reject(400, "线路未声明此字段")
	}
	return out, nil
}

func (q *request) receiveFrame(src device.Source) (object, error) {
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(q.raw, &head) != nil || src.Kind != "" && head.Type != src.Kind {
		return nil, reject(400, "设备帧类型不符")
	}
	allowed := []string{"type", "messageId", "capability", "observedAt", "operationId"}
	purpose := "REPORT"
	switch head.Type {
	case "LOG":
		if !q.api.Plan.Has("logs") {
			return nil, reject(403, "日志接入未启用")
		}
		allowed = []string{"type", "messageId", "capability", "observedAt", "message", "level", "historical"}
	case "EVENT":
		if !q.api.Plan.Has("events") {
			return nil, reject(403, "事件接入未启用")
		}
		allowed = []string{"type", "messageId", "capability", "observedAt", "eventType", "typeVersion", "level", "data", "historical"}
	case "REPORT", "STATE":
		if !q.api.Plan.Has("telemetry") {
			return nil, reject(403, "属性接入未启用")
		}
		allowed = append(allowed, "data", "historical", "quality", "clear")
	case "RECEIPT", "PROGRESS":
		if !q.api.Plan.Receipt("actions") || src.Retained || src.Historical {
			return nil, reject(403, "无效的操作消息来源")
		}
		purpose = "RECEIPT"
		if head.Type == "PROGRESS" {
			allowed = append(allowed, "progress")
		} else {
			allowed = append(allowed, "status", "result")
		}
	default:
		return nil, reject(400, "不支持该设备帧")
	}
	o, err := q.nodeBody(allowed...)
	if err != nil {
		return nil, err
	}
	if v, ok := o["historical"]; ok {
		h, valid := v.(bool)
		if !valid {
			return nil, reject(400, "历史标记无效")
		}
		src.Historical = src.Historical || h
	}
	m := deviceMessage{Source: src, Received: now(), Kind: head.Type, Message: field(o, "messageId"), Operation: field(o, "operationId")}
	if m.Ref, err = messageCapability(o["capability"]); err != nil {
		return nil, err
	}
	if m.Observed, err = deviceObserved(o, m.Received); err != nil {
		return nil, err
	}
	_, hasOp := o["operationId"]
	if !nodeMessageID.MatchString(m.Message) || (hasOp || purpose == "RECEIPT") && !nodeMessageID.MatchString(m.Operation) || nodeSecret.MatchString(m.Message+m.Operation) {
		return nil, reject(400, "消息或操作编号无效")
	}
	r, key, err := q.messageRoute(&m, purpose)
	if err != nil {
		return nil, err
	}
	if key != "" && (strings.Contains(m.Message, key) || strings.Contains(m.Operation, key)) {
		return nil, reject(400, "消息包含敏感字段")
	}
	if m.Kind == "LOG" {
		return q.deviceLog(m, o, key)
	}
	if purpose == "REPORT" {
		data, e := r.inbound(o["data"])
		if e != nil || sensitiveDeviceValues(data, key) {
			return nil, reject(400, "上报字段无效")
		}
		if m.Kind == "EVENT" {
			o["data"] = data
			return q.deviceEvent(m, o, key)
		}
		if e = r.inboundAttributes(o); e != nil {
			return nil, e
		}
		return q.persistReport(m.Node, m.Ref, m.Message, data, o, m.Source)
	}
	return q.applyDeviceFeedback(m, o, r, key)
}

func (q *request) applyDeviceFeedback(m deviceMessage, o object, route channelRoute, key string) (object, error) {
	if e := q.checkDrainReceipt(strings.ToLower(m.Source.Protocol), m.Operation); e != nil {
		return nil, e
	}
	query := `select x.status,x.deadline_at,f.origin_json,f.progress from node_action_targets x join node_operation_routes f on f.operation_id=x.operation_id
 where x.operation_id=? and x.node_id=? and x.sent_at is not null and x.capability_id=? and x.capability_version=? and f.receipt_json=?`
	if q.api.Database.Dialect == "postgres" {
		query += " for update of x,f"
	}
	rows, e := q.rows(query, m.Operation, m.Node, m.Ref.ID, m.Ref.Version, encode(route))
	if e != nil {
		return nil, e
	}
	if len(rows) != 1 {
		return nil, reject(403, "回执与原操作不匹配")
	}
	target := rows[0]
	m.Origin = field(target, "origin_json")
	digest := tokenHash(encode(o))
	prev, e := q.rows("select digest,disposition from node_message_records where node_id=? and kind=? and message_id=?", m.Node, m.Kind, m.Message)
	if e != nil {
		return nil, e
	}
	ack := func(d string) object { return object{"messageId": m.Message, "disposition": d} }
	if len(prev) > 0 {
		if prev[0]["digest"] != digest {
			return nil, reject(409, "编号已用于其他操作消息")
		}
		return ack(field(prev[0], "disposition")), nil
	}
	disposition := "APPLIED"
	if m.Kind == "PROGRESS" || o["status"] == "ACCEPTED" {
		if o["result"] != nil {
			return nil, reject(400, "受理不能携带结果")
		}
		var progress int64
		if m.Kind == "PROGRESS" {
			n, ok := o["progress"].(float64)
			progress = int64(n)
			if !ok || n != float64(progress) || progress < 0 || progress > 100 {
				return nil, reject(400, "进度需为 0 至 100 的整数")
			}
		}
		if target["status"] != "DISPATCHING" && target["status"] != "ACCEPTED" || target["deadline_at"].(int64) < now() {
			disposition = "LATE"
		} else {
			if m.Kind == "PROGRESS" {
				if last, ok := target["progress"].(int64); ok && last > progress {
					return nil, reject(409, "进度不能回退")
				}
				if _, e = q.exec("update node_operation_routes set progress=?,last_progress_at=? where operation_id=?", progress, m.Received, m.Operation); e != nil {
					return nil, e
				}
			}
			_, e = q.exec("update node_action_targets set status='ACCEPTED' where operation_id=? and status='DISPATCHING'", m.Operation)
		}
	} else {
		if value, ok := o["result"]; ok {
			if o["result"], e = route.inbound(value); e != nil {
				return nil, e
			}
		}
		data, err := q.receiptData(m.Ref, o, key)
		if err != nil {
			return nil, err
		}
		disposition, e = q.recordNodeReceipt(m.Operation, field(o, "status"), data)
	}
	if e != nil {
		return nil, e
	}
	return ack(disposition), q.saveMessage(m, digest, disposition)
}
