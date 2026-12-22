package control

import (
	"context"
	"encoding/json"
	"regexp"
	"time"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/go-chi/chi/v5"
)

const reportRetention = int64(30 * 24 * time.Hour / time.Millisecond)

var nodeMessageID = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$")

func (a *API) nodeReportRoutes(r chi.Router) {
	a.route(r, "POST", "nodes/{id}/reports", 200, public, func(q *request) (any, error) {
		return q.jobTransaction(func() (any, error) { return q.receiveNodeReport(chi.URLParam(q.Request, "id")) })
	})
	a.route(r, "GET", "nodes/{id}/reports", 200, signed, signedSnapshot(nodeReportHistory))
}

// API messages use the versioned key shown in the protocol, not the name
// displayed in the editor. Reject extra fields rather than guessing.
func messageCapability(raw any) (nodeCapabilityRef, error) {
	o, _ := raw.(object)
	id, v := field(o, "key"), nodeInt(o["version"])
	if len(o) != 2 || id == "" || v == 0 {
		return nodeCapabilityRef{}, reject(400, "请指定唯一的能力键和版本")
	}
	return nodeCapabilityRef{id, v}, nil
}

func (q *request) receiveNodeReport(id string) (any, error) {
	grant, e := q.nodeGrant("REPORT", id)
	if e != nil {
		return nil, e
	}
	if len(q.raw) > gatewayPacketLimit {
		return nil, reject(413, "上报正文过大")
	}
	o, e := q.nodeBody("messageId", "capability", "observedAt", "data")
	if e != nil {
		return nil, e
	}
	message := field(o, "messageId")
	ref, err := messageCapability(o["capability"])
	data, ok := o["data"].(object)
	if err != nil || !nodeMessageID.MatchString(message) || !ok || len(data) == 0 {
		return nil, reject(400, "请核对消息编号、能力与采集数据")
	}
	if ref.ID != grant.Capability || ref.Version != grant.Version {
		return nil, reject(403, "上报身份与能力版本不匹配")
	}
	src := device.Source{Protocol: "HTTPS", Endpoint: "https:direct", External: id, Revision: grant.Revision}
	if sensitiveDeviceValues(data, "") || nodeSecret.MatchString(message) {
		return nil, reject(400, "上报含有敏感字段")
	}
	return q.persistReport(id, ref, message, data, o, src)
}

func deviceObserved(o object, received int64) (int64, error) {
	stamp, ok := o["observedAt"].(float64)
	observed := int64(stamp)
	if !ok || float64(observed) != stamp || observed < received-reportRetention || observed > received+120000 {
		return 0, reject(400, "采集时间需使用毫秒时间戳，允许补传 30 天内数据，时钟最多领先 2 分钟")
	}
	return observed, nil
}

func (q *request) persistReport(id string, ref nodeCapabilityRef, message string, data, o object, src device.Source) (object, error) {
	received := now()
	observed, err := deviceObserved(o, received)
	if err != nil {
		return nil, err
	}
	bindings, err := q.effectiveNodeBindings([]string{id})
	if err != nil {
		return nil, err
	}
	b, ok := findNodeBinding(bindings[id], ref.ID, ref.Version)
	if !ok || !b.Ready || b.Direction != "REPORT" {
		return nil, reject(403, "节点未开放此上报能力")
	}
	// An exact retry keeps its original acknowledgement even if instance
	// limits have since tightened. Never apply defaults to a missing reading.
	canonical := encode(data)
	if _, err = nodeValues(b.Fields, data, false); err != nil {
		prev, e := q.previousReport(id, message, ref, observed, canonical)
		if e != nil || prev != nil {
			return prev, e
		}
		return nil, err
	}
	res, err := q.exec(`insert into node_reports(node_id,message_id,capability_id,capability_version,observed_at,received_at,data_json)
 values(?,?,?,?,?,?,?) on conflict(node_id,message_id) do nothing`, id, message, ref.ID, ref.Version, observed, received, canonical)
	if err != nil {
		return nil, err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if count == 0 {
		prev, e := q.previousReport(id, message, ref, observed, canonical)
		if e == nil && prev == nil {
			return nil, reject(409, "消息记录已清理，请核对采集时间")
		}
		return prev, e
	}
	// One atomic comparison, including a deterministic tie-breaker for the
	// same millisecond. An old packet cannot move observation time backwards.
	_, err = q.exec(`insert into node_report_latest(node_id,capability_id,capability_version,message_id,observed_at,received_at,data_json)
 values(?,?,?,?,?,?,?) on conflict(node_id,capability_id,capability_version) do update set
 message_id=excluded.message_id,observed_at=excluded.observed_at,received_at=excluded.received_at,data_json=excluded.data_json
 where excluded.observed_at>node_report_latest.observed_at or (excluded.observed_at=node_report_latest.observed_at and excluded.message_id>node_report_latest.message_id)`, id, ref.ID, ref.Version, message, observed, received, canonical)
	if err != nil {
		return nil, err
	}
	m := deviceMessage{Node: id, Ref: ref, Source: src, Message: message, Kind: "REPORT", Observed: observed, Received: received, Operation: field(o, "operationId")}
	if err = q.saveMessage(m, tokenHash(canonical), "APPLIED"); err != nil {
		return nil, err
	}
	return object{"messageId": message, "observedAt": observed, "receivedAt": received}, nil
}
func (q *request) previousReport(id, message string, ref nodeCapabilityRef, observed int64, data string) (object, error) {
	rows, e := q.rows(`select capability_id,capability_version,observed_at,received_at,data_json from node_reports where node_id=? and message_id=?`, id, message)
	if e != nil || len(rows) == 0 {
		return nil, e
	}
	r := rows[0]
	if r["capability_id"] != ref.ID || r["capability_version"] != int64(ref.Version) || r["observed_at"] != observed || r["data_json"] != data {
		return nil, reject(409, "消息编号已用于其他内容")
	}
	return object{"messageId": message, "observedAt": observed, "receivedAt": r["received_at"]}, nil
}

func reportFreshness(observed, interval, at int64) string {
	if observed == 0 {
		return "NEVER"
	}
	if at > observed+interval*2000 {
		return "STALE"
	}
	return "FRESH"
}

// One query for a page, with fields chosen by the node's pinned template.
// No HTTP calls and no updates to node, group or credential revisions.
func (q *request) nodeReportSummaries(nodes []object, ids []string) error {
	rows, e := q.rows(`select b.node_id,c.id,c.version,c.fields_json,t.summary_json,b.interval_seconds,l.observed_at,l.received_at,l.data_json,
 (select max(h.received_at) from node_reports h where h.node_id=n.id) as contact_at
 from node_bindings b join nodes n on n.id=b.node_id join node_type_versions t on t.type_id=n.type_id and t.version=n.type_version
 join node_capabilities c on c.id=b.capability_id and c.version=b.capability_version and c.direction='REPORT'
 left join node_report_latest l on l.node_id=n.id and l.capability_id=c.id and l.capability_version=c.version
 where b.node_id in (`+q.listParam()+") and b.enabled=1 and c.state='PUBLISHED'", encode(ids))
	if e != nil {
		return e
	}
	byID := map[string]map[string]object{}
	fields := map[string][]nodeSummaryField{}
	last := map[string]int64{}
	at := now()
	for _, row := range rows {
		id, capability := field(row, "node_id"), field(row, "id")
		if byID[id] == nil {
			byID[id] = map[string]object{}
			var summary []nodeSummaryField
			if e = json.Unmarshal([]byte(field(row, "summary_json")), &summary); e != nil {
				return e
			}
			fields[id] = summary
		}
		received, _ := row["received_at"].(int64)
		contact, _ := row["contact_at"].(int64)
		last[id] = max(last[id], received, contact)
		observed, _ := row["observed_at"].(int64)
		var spec []nodeField
		if e = json.Unmarshal([]byte(field(row, "fields_json")), &spec); e != nil {
			return e
		}
		var data object
		if row["data_json"] != nil {
			if e = json.Unmarshal([]byte(field(row, "data_json")), &data); e != nil {
				return e
			}
		}
		for _, k := range fields[id] {
			if k.ID != capability {
				continue
			}
			for _, f := range spec {
				if f.Key == k.Key {
					byID[id][k.ID+"/"+k.Key] = object{"id": capability, "version": row["version"], "key": f.Key, "label": f.Label, "unit": f.Unit, "value": data[k.Key], "observedAt": row["observed_at"], "freshness": reportFreshness(observed, row["interval_seconds"].(int64), at)}
				}
			}
		}
	}
	for _, n := range nodes {
		id := field(n, "id")
		if byID[id] == nil {
			continue
		}
		if last[id] > 0 {
			n["lastContactAt"] = last[id]
		}
		summary := []object{}
		for _, k := range fields[id] {
			if v := byID[id][k.ID+"/"+k.Key]; v != nil {
				summary = append(summary, v)
			}
		}
		n["summary"] = summary
	}
	return nil
}

// Delete in bounded chunks so a backlog never holds a write transaction
// across the full history. Keep the last known reading for offline nodes.
func (a *API) NodeReportSweep(owner failureOwner) func(context.Context, int64) error {
	return func(ctx context.Context, at int64) error {
		q := a.recoveryRequest(ctx)
		for range 20 {
			out, err := q.jobTransaction(func() (any, error) {
				if e := owner(ctx, q.tx); e != nil {
					return nil, e
				}
				r, e := q.exec(`delete from node_reports where (node_id,message_id) in
    (select node_id,message_id from node_reports where observed_at<? order by observed_at,node_id,message_id limit 2000)`, at-reportRetention)
				if e != nil {
					return nil, e
				}
				n, e := r.RowsAffected()
				if e != nil {
					return nil, e
				}
				r, e = q.exec(`delete from node_message_records where (node_id,kind,message_id) in
    (select node_id,kind,message_id from node_message_records where observed_at<? order by observed_at,node_id,kind,message_id limit 2000)`, at-reportRetention)
				if e != nil {
					return nil, e
				}
				m, e := r.RowsAffected()
				return max(n, m), e
			})
			if err != nil || out.(int64) < 2000 {
				return err
			}
		}
		return nil
	}
}
