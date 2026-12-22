package control

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/google/uuid"
)

const eventRetention = int64(30 * 86400000)
const eventLiveWindow = int64(120000)

var eventName = regexp.MustCompile("^[a-z][a-z0-9_-]{0,31}([.][a-z][a-z0-9_-]{0,31}){1,3}$")

// Event IDs identify stored facts. The event key is supplied by the origin.
// Cause, depth and evidence are only assembled from trusted sources.
type resourceEvent struct {
	ID         string            `json:"id"`
	Source     resourceRef       `json:"source"`
	Capability nodeCapabilityRef `json:"capability"`
	Project    string            `json:"projectId,omitempty"`
	Origin     string            `json:"origin"`
	Key        string            `json:"eventKey"`
	Type       string            `json:"eventType"`
	Version    int               `json:"typeVersion"`
	Level      string            `json:"level"`
	Occurred   int64             `json:"occurredAt"`
	Received   int64             `json:"receivedAt"`
	Live       bool              `json:"live"`
	Data       object            `json:"data"`
	Trace      string            `json:"traceId"`
	Cause      string            `json:"causeId,omitempty"`
	Depth      int               `json:"depth"`
	Evidence   object            `json:"evidence,omitempty"`
}

func recentEvent(at, received int64) bool { return at <= received && at >= received-eventLiveWindow }
func eventLevel(s string) bool {
	return slices.Contains([]string{"INFO", "WARNING", "ERROR", "RECOVERY"}, s)
}

func (q *request) publishResourceEvent(v *resourceEvent) (bool, error) {
	if !q.api.Plan.Has("events") {
		return false, nil
	}
	if q.tx == nil || v.Source.ID == "" || v.Source.Kind == "" || v.Key == "" || !eventName.MatchString(v.Type) || !eventLevel(v.Level) || v.Origin == "" || v.Occurred <= 0 || v.Received <= 0 {
		return false, errors.New("invalid transactional event")
	}
	if v.Version == 0 {
		v.Version = 1
	}
	if v.Data == nil {
		v.Data = object{}
	}
	if v.Evidence == nil {
		v.Evidence = object{}
	}
	if v.ID == "" {
		v.ID = uuid.NewString()
	}
	if e := q.inheritEventTrace(v); e != nil {
		return false, e
	}
	if v.Trace == "" {
		v.Trace = v.ID
	}
	v.Live = v.Live && recentEvent(v.Occurred, v.Received)
	digest := tokenHash(encode([]any{v.Type, v.Version, v.Capability, v.Level, v.Occurred, v.Data, v.Cause, v.Evidence["historical"]}))
	r, err := q.exec(`insert into resource_events(id,source_kind,source_id,project_id,source_version,origin,event_key,event_type,type_version,level,
 capability_id,capability_version,occurred_at,received_at,live,data_json,trace_id,cause_id,depth,evidence_json,digest)
 values(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) on conflict(source_kind,source_id,origin,event_key) do nothing`,
		v.ID, v.Source.Kind, v.Source.ID, v.Project, v.Source.Version, v.Origin, v.Key, v.Type, v.Version, v.Level, v.Capability.ID, v.Capability.Version, v.Occurred, v.Received, nodeBit(v.Live), encode(v.Data), v.Trace, v.Cause, v.Depth, encode(v.Evidence), digest)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		var original string
		if err = q.row("select id,trace_id,received_at,digest from resource_events where source_kind=? and source_id=? and origin=? and event_key=?", v.Source.Kind, v.Source.ID, v.Origin, v.Key).Scan(&v.ID, &v.Trace, &v.Received, &original); err != nil {
			return false, err
		}
		if original != digest {
			return false, reject(409, "相同事件编号的内容不一致")
		}
		_, err = q.exec("update resource_event_deliveries set duplicates=duplicates+1 where event_id=?", v.ID)
		return false, err
	}
	_, err = q.exec(`insert into resource_event_deliveries(event_id,consumer_id,revision,status,due_at,updated_at)
 select ?,c.id,c.revision,'PENDING',?,? from resource_event_consumers c join resource_event_targets t on t.consumer_id=c.id
 where (c.destination not in ('INBOX','NOTICE') or exists(select 1 from project_resource_grants g where g.id=c.grant_id and g.status='ACTIVE' and g.revision=c.grant_revision))
 and c.enabled=1 and t.source_kind=? and t.source_id=? and t.capability_id=? and t.capability_version=?
 and c.topic=? and c.type_version=? and (?='' or c.project_id=?) and c.created_at<=?`,
		v.ID, v.Received, v.Received, v.Source.Kind, v.Source.ID, v.Capability.ID, v.Capability.Version, v.Type, v.Version, v.Project, v.Project, v.Received)
	return true, err
}

func eventFromRow(r object) (resourceEvent, error) {
	v := resourceEvent{ID: field(r, "id"), Source: newResourceRef(field(r, "source_kind"), field(r, "source_id")), Project: field(r, "project_id"),
		Origin: field(r, "origin"), Key: field(r, "event_key"), Type: field(r, "event_type"), Version: int(r["type_version"].(int64)), Level: field(r, "level"),
		Capability: nodeCapabilityRef{field(r, "capability_id"), int(r["capability_version"].(int64))}, Occurred: r["occurred_at"].(int64), Received: r["received_at"].(int64), Live: r["live"] == int64(1),
		Trace: field(r, "trace_id"), Cause: field(r, "cause_id"), Depth: int(r["depth"].(int64))}
	v.Source.Version = r["source_version"].(int64)
	if e := json.Unmarshal([]byte(field(r, "data_json")), &v.Data); e != nil {
		return v, e
	}
	err := json.Unmarshal([]byte(field(r, "evidence_json")), &v.Evidence)
	return v, err
}

func (q *request) directObservation(id, kind string, fields ...string) (deviceMessage, object, error) {
	grant, e := q.nodeGrant("REPORT", id)
	if e != nil {
		return deviceMessage{}, nil, e
	}
	if len(q.raw) > gatewayPacketLimit {
		return deviceMessage{}, nil, reject(413, "设备消息过大")
	}
	o, e := q.nodeBody(append(fields, "messageId", "observedAt", "capability", "historical")...)
	if e != nil {
		return deviceMessage{}, nil, e
	}
	ref, e := messageCapability(o["capability"])
	if e != nil || ref.ID != grant.Capability || ref.Version != grant.Version {
		return deviceMessage{}, nil, reject(403, "上报身份与能力版本不匹配")
	}
	src := device.Source{Protocol: "HTTPS", Endpoint: "https:direct", External: id, Revision: grant.Revision}
	if raw, ok := o["historical"]; ok {
		h, valid := raw.(bool)
		if !valid {
			return deviceMessage{}, nil, reject(400, "历史标记无效")
		}
		src.Historical = h
	}
	m := deviceMessage{Node: id, Ref: ref, Message: field(o, "messageId"), Kind: kind, Source: src, Received: now()}
	if !nodeMessageID.MatchString(m.Message) || nodeSecret.MatchString(m.Message) {
		return m, nil, reject(400, "消息编号无效")
	}
	m.Observed, e = deviceObserved(o, m.Received)
	return m, o, e
}

func (q *request) deviceEvent(m deviceMessage, o object, key string) (object, error) {
	data, ok := o["data"].(object)
	typ, level, version := field(o, "eventType"), field(o, "level"), nodeInt(o["typeVersion"])
	if !ok || !eventName.MatchString(typ) || !strings.HasPrefix(typ, "device.") || !eventLevel(level) || version < 1 || version > 1000000 || sensitiveDeviceValues(data, key) || nodeSecret.MatchString(typ) || m.Operation != "" {
		return nil, reject(400, "请检查设备事件类型、分级、版本和数据")
	}
	bindings, e := q.effectiveNodeBindings([]string{m.Node})
	if e != nil {
		return nil, e
	}
	b, found := findNodeBinding(bindings[m.Node], m.Ref.ID, m.Ref.Version)
	if !found || !b.Enabled || b.Direction != "REPORT" {
		return nil, grantDenied()
	}
	fields := slices.Clone(b.Fields)
	for i := range fields {
		fields[i].Required = false
	}
	if _, e = nodeValues(fields, data, false); e != nil {
		return nil, e
	}
	v := resourceEvent{Source: newResourceRef("NODE", m.Node), Capability: m.Ref, Origin: "DEVICE", Key: m.Message, Type: typ, Version: version, Level: level,
		Occurred: m.Observed, Received: m.Received, Live: !m.Source.Historical && !m.Source.Retained, Data: data,
		Evidence: object{"protocol": m.Source.Protocol, "historical": m.Source.Historical, "retained": m.Source.Retained}}
	created, e := q.publishResourceEvent(&v)
	if e != nil {
		return nil, e
	}
	if created {
		if e = q.saveMessage(m, tokenHash(encode(o)), "APPLIED"); e != nil {
			return nil, e
		}
		if v.Live {
			if e = q.observePresence(m, int64(b.Interval)); e != nil {
				return nil, e
			}
		}
	}
	return object{"id": v.ID, "messageId": v.Key, "receivedAt": v.Received, "traceId": v.Trace}, nil
}
