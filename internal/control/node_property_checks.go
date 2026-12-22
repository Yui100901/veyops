package control

import (
	"encoding/json"
)

// Capture only declared, typed actuator setpoints. Do not persist the
// sealed parameter map in a measurement or derive observations from it.
func (q *request) expectProperties(node, operation string, p nodeActionPlan) error {
	if !q.api.Plan.Has("telemetry") {
		return nil
	}
	rows, err := q.rows(`select c.id,c.version,c.fields_json from node_bindings b join node_capabilities c on b.capability_id=c.id and b.capability_version=c.version
 where b.node_id=? and b.enabled=1 and c.state='PUBLISHED' and c.direction='REPORT'`, node)
	if err != nil {
		return err
	}
	for _, r := range rows {
		var fields []nodeField
		if e := json.Unmarshal([]byte(field(r, "fields_json")), &fields); e != nil {
			return e
		}
		for _, f := range fields {
			s := f.SetBy
			if s == nil || s.Key != p.Intent.Capability.ID || s.Version != p.Intent.Capability.Version {
				continue
			}
			value, ok := p.Intent.Parameters[s.Parameter]
			if !ok {
				continue
			}
			if !f.accepts(value) || sensitiveDeviceValues(object{f.Key: value}, "") {
				return reject(400, "期望值超出报告属性约束")
			}
			_, err = q.exec(`insert into node_property_checks(operation_id,node_id,capability_id,capability_version,field_key,expected_json,within_seconds)
 values(?,?,?,?,?,?,?)`, operation, node, r["id"], r["version"], f.Key, encode(value), s.Within)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// Exact operation correlation is required. A sample may resolve a setpoint
// once, after dispatch and within the verification window. An older command
// can never be confirmed by a newer observation after a second dispatch.
func (q *request) verifyProperty(m deviceMessage, key string, value any) error {
	if m.Operation == "" {
		return nil
	}
	_, e := q.exec(`update node_property_checks set measured_json=?,message_id=?,observed_at=?,received_at=?,protocol=?
 where operation_id=? and node_id=? and capability_id=? and capability_version=? and field_key=? and message_id is null
 and exists(select 1 from node_action_targets x where x.operation_id=node_property_checks.operation_id and x.sent_at is not null
 and x.sent_at<=? and x.sent_at<=? and x.sent_at+node_property_checks.within_seconds*1000>=?
 and x.sent_at+node_property_checks.within_seconds*1000>=? and not exists
 (select 1 from node_property_checks b join node_action_targets t on b.operation_id=t.operation_id
 where b.node_id=x.node_id and b.capability_id=node_property_checks.capability_id and b.capability_version=node_property_checks.capability_version
 and b.field_key=node_property_checks.field_key and t.sent_at is not null and t.queued_at>x.queued_at))`,
		encode(value), m.Message, m.Observed, m.Received, m.Source.Protocol, m.Operation, m.Node, m.Ref.ID, m.Ref.Version, key, m.Observed, m.Received, m.Observed, m.Received)
	return e
}

func (q *request) propertyChecks(node string) ([]object, error) {
	rows, e := q.rows(`select * from (select c.operation_id as "operationId",c.capability_id as id,c.capability_version as version,c.field_key as "key",
 c.expected_json,c.measured_json,c.message_id as "messageId",c.observed_at as "observedAt",c.received_at as "receivedAt",c.protocol,
 x.task_id as "taskId",x.status as "outcome",x.sent_at as "sentAt",x.queued_at as "queuedAt",x.sent_at+c.within_seconds*1000 as "verifyBy",r.progress,
 max(case when x.sent_at is not null then x.queued_at end) over (partition by c.capability_id,c.capability_version,c.field_key) as last_sent,
 row_number() over (partition by c.capability_id,c.capability_version,c.field_key order by x.queued_at desc) as position
 from node_property_checks c join node_action_targets x on x.operation_id=c.operation_id join node_operation_routes r on r.operation_id=c.operation_id
 where c.node_id=?) checks where position<=10 order by "queuedAt" desc,"key" limit 500`, node)
	if e != nil {
		return nil, e
	}
	for _, r := range rows {
		for col, k := range map[string]string{"expected_json": "expected", "measured_json": "measured"} {
			if raw := field(r, col); raw != "" {
				var v any
				if err := json.Unmarshal([]byte(raw), &v); err != nil {
					return nil, err
				}
				r[k] = v
			}
		}
		state := field(r, "outcome")
		switch {
		case r["measured_json"] != nil:
			state = "VERIFIED"
			if r["measured_json"] != r["expected_json"] {
				state = "MISMATCH"
			}
		case r["sentAt"] == nil:
		case r["outcome"] == "FAILED" || r["outcome"] == "CANCELLED":
		case r["last_sent"] != r["queuedAt"]:
			state = "SUPERSEDED"
		case r["verifyBy"].(int64) < now():
			state = "TIMEOUT"
		case r["outcome"] == "SUCCESS":
			state = "AWAITING_SAMPLE"
		case r["progress"] != nil && r["outcome"] == "ACCEPTED":
			state = "EXECUTING"
		}
		r["state"] = state
		delete(r, "last_sent")
		delete(r, "position")
		delete(r, "expected_json")
		delete(r, "measured_json")
	}
	return append([]object{}, rows...), nil
}
