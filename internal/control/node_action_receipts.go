package control

import (
	"database/sql"
	"errors"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
)

func (a *API) nodeReceiptRoutes(r chi.Router) {
	a.route(r, "POST", "node-actions/{operation}/receipt", 200, public, receiveNodeReceipt)
	a.route(r, "POST", "node-actions/{operation}/resolve", 200, admin, resolveNodeOperation)
}

func (q *request) markNodeUnknown(op, message string) error {
	res, err := q.exec(`update node_action_targets set status='NEEDS_ATTENTION',finished_at=?,error_summary=? where operation_id=? and status in ('DISPATCHING','ACCEPTED')`, now(), message, op)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if n == 0 || err != nil {
		return err
	}
	return q.audit("node.action.uncertain", "node-operation", op, nil)
}

var nodeSecret = regexp.MustCompile(`(?i)vn[rc]_[a-f0-9]{64}|bearer[[:space:]]+[[:graph:]]+`)

func (q *request) receiptData(ref nodeCapabilityRef, o object, key string) (object, error) {
	status := field(o, "status")
	if status != "SUCCESS" && status != "FAILED" {
		return nil, reject(400, "回执必须给出成功或失败结果")
	}
	c, err := q.nodeCapability(ref.ID, ref.Version)
	if err != nil {
		return nil, err
	}
	data := object{}
	if value, ok := o["result"]; ok {
		data = obj(value)
		if data == nil {
			return nil, reject(400, "回执结果应为对象")
		}
	}
	if status == "FAILED" && len(data) == 0 {
		return data, nil
	}
	if _, err = nodeValues(c.Result, data, false); err != nil {
		return nil, reject(400, "回执不符合结果定义")
	}
	// No unstructured upstream error strings are copied into task records.
	if sensitiveDeviceValues(data, key) {
		return nil, reject(400, "回执包含敏感字段")
	}
	return data, nil
}

func (q *request) synchronousReceipt(operation string, ref nodeCapabilityRef, raw []byte, key string) error {
	probe := *q
	probe.raw = raw
	o, e := probe.nodeBody("operationId", "status", "result")
	if e != nil || o["operationId"] != operation {
		return q.markNodeUnknown(operation, "网关响应与操作不匹配")
	}
	if o["status"] == "ACCEPTED" && o["result"] == nil {
		_, e = q.exec("update node_action_targets set status='ACCEPTED' where operation_id=? and status='DISPATCHING'", operation)
		return e
	}
	data, e := q.receiptData(ref, o, key)
	if e != nil {
		return q.markNodeUnknown(operation, "网关响应未能确认结果")
	}
	_, e = q.recordNodeReceipt(operation, field(o, "status"), data)
	return e
}

func receiveNodeReceipt(q *request) (any, error) {
	op := chi.URLParam(q.Request, "operation")
	// Preserve conflicting evidence even when returning a 409 to the sender.
	disposition, err := q.jobTransaction(func() (any, error) {
		if len(q.raw) > gatewayPacketLimit {
			return nil, reject(413, "回执报文过大")
		}
		o, e := q.nodeBody("nodeId", "gatewayId", "externalId", "capability", "status", "result")
		if e != nil {
			return nil, e
		}
		grant, e := q.nodeGrant("RECEIPT", field(o, "nodeId"))
		if e != nil {
			return nil, e
		}
		if e = q.checkDrainReceipt("https", op); e != nil {
			return nil, e
		}
		denied := reject(403, "回执身份与原操作不匹配")
		ref, e := messageCapability(o["capability"])
		if e != nil || ref.ID != grant.Capability || ref.Version != grant.Version {
			return nil, denied
		}
		var credential string
		e = q.row(`select g.credential_id from node_action_targets x join node_operation_routes f on f.operation_id=x.operation_id and f.receipt_protocol='HTTPS' join node_gateway_devices d on d.node_id=x.node_id and d.external_id=x.external_id and d.gateway_id=x.gateway_id
    join node_gateways g on g.id=d.gateway_id and g.status='ACTIVE'
    where x.operation_id=? and x.node_id=? and x.gateway_id=? and x.external_id=? and x.capability_id=? and x.capability_version=? and x.receipt_revision=?`,
			op, grant.Node, field(o, "gatewayId"), field(o, "externalId"), ref.ID, ref.Version, grant.Revision).Scan(&credential)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, denied
		}
		if e != nil {
			return nil, e
		}
		key, _, e := q.gatewayKey(credential)
		if e != nil {
			return nil, denied
		}
		data, e := q.receiptData(ref, o, key)
		if e != nil {
			return nil, e
		}
		return q.recordNodeReceipt(op, field(o, "status"), data)
	})
	if err != nil {
		return nil, err
	}
	if disposition == "CONFLICT" {
		return nil, actionConflict("RECEIPT_CONFLICT", "回执与已有结果不同，已保留证据", nil)
	}
	return object{"recorded": true, "disposition": disposition}, nil
}

// Both synchronous responses and callbacks serialize on the operation, not
// on the current membership of a group. A late reply never rewrites history.
func (q *request) recordNodeReceipt(op, status string, result object) (string, error) {
	query := `select status,receipt_hash,deadline_at,sent_at from node_action_targets where operation_id=?`
	if q.api.Database.Dialect == "postgres" {
		query += " for update"
	}
	rows, e := q.rows(query, op)
	if e != nil {
		return "", e
	}
	if len(rows) == 0 || rows[0]["sent_at"] == nil {
		return "", reject(409, "该操作未发送，不能接收回执")
	}
	r := rows[0]
	digest := tokenHash(encode([]any{status, result}))
	records, e := q.rows("select disposition from node_receipt_evidence where operation_id=? and receipt_hash=?", op, digest)
	if e != nil {
		return "", e
	}
	if len(records) > 0 {
		return field(records[0], "disposition"), nil
	}
	at := now()
	disposition := "APPLIED"
	switch {
	case r["receipt_hash"] != nil:
		disposition = "CONFLICT"
	case r["status"] == "DISPATCHING" || r["status"] == "ACCEPTED":
		if r["deadline_at"].(int64) < at {
			disposition = "LATE"
			if e = q.markNodeUnknown(op, "回执到达时已超时"); e != nil {
				return "", e
			}
		} else {
			var summary any
			if status == "FAILED" {
				summary = "设备明确报告失败"
			}
			_, e = q.exec("update node_action_targets set status=?,receipt_hash=?,result_json=?,finished_at=?,error_summary=? where operation_id=?", status, digest, encode(result), at, summary, op)
			if e != nil {
				return "", e
			}
		}
	default:
		disposition = "LATE"
	}
	_, e = q.exec("insert into node_receipt_evidence(operation_id,receipt_hash,received_at,disposition,outcome,result_json) values(?,?,?,?,?,?)", op, digest, at, disposition, status, encode(result))
	if e != nil {
		return "", e
	}
	// Legacy callbacks have no separate message id. Use their immutable
	// evidence hash and operation as the replay key for the common ledger.
	_, e = q.exec(`insert into node_message_records
 (node_id,message_id,kind,capability_id,capability_version,protocol,endpoint_id,external_id,observed_at,received_at,operation_id,origin_json,digest,disposition)
 select x.node_id,?,'RECEIPT',x.capability_id,x.capability_version,o.receipt_protocol,o.receipt_endpoint_id,o.receipt_external_id,?,?,x.operation_id,o.origin_json,?,?
 from node_action_targets x join node_operation_routes o on o.operation_id=x.operation_id where x.operation_id=? and o.protocol='GATEWAY'`, tokenHash(op+digest), at, at, digest, disposition, op)
	if e != nil {
		return "", e
	}
	return disposition, q.audit("node.action.receipt", "node-operation", op, object{"disposition": disposition, "outcome": status})
}

func resolveNodeOperation(q *request) (any, error) {
	op := chi.URLParam(q.Request, "operation")
	o, err := q.nodeBody("outcome", "note")
	if err != nil {
		return nil, err
	}
	status, note := field(o, "outcome"), strings.TrimSpace(field(o, "note"))
	if status != "SUCCESS" && status != "FAILED" || !validText(note, 1, 500) || secretAssignment.MatchString(note) || nodeSecret.MatchString(note) {
		return nil, reject(400, "请选择实际结果并填写不含凭据的核实说明")
	}
	query := `select t.id,t.status from tasks t join node_action_targets x on t.id=x.task_id where x.operation_id=? and t.deleted_at is null`
	if q.api.Database.Dialect == "postgres" {
		query += " for update of t"
	}
	var id, state string
	err = q.row(query, op).Scan(&id, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "操作不存在")
	}
	if err != nil {
		return nil, err
	}
	if state != "NEEDS_ATTENTION" {
		return nil, reject(409, "请等待任务结束，仅能核实结果不明的操作")
	}
	var reason any
	if status == "FAILED" {
		reason = "人工核实失败"
	}
	res, err := q.exec(`update node_action_targets set status=?,resolution=?,resolved_by=?,resolved_at=?,error_summary=? where operation_id=? and status='NEEDS_ATTENTION'`, status, note, q.user.ID, now(), reason, op)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, reject(409, "该操作已核实或不需要核实")
	}
	if err = q.summarizeNodeAction(id, false, true); err != nil {
		return nil, err
	}
	return success(), q.audit("node.action.resolve", "node-operation", op, object{"outcome": status, "taskId": id})
}
