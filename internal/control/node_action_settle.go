package control

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/google/uuid"
)

// Called only with the current task locked by the lease owner, the recovery
// owner, or the transaction cancelling a still-pending task.
func (a *API) SettleNodeAction(ctx context.Context, tx *sql.Tx, id string, cancelled, interrupted bool) error {
	q := a.recoveryRequest(ctx)
	q.tx = tx
	if a.Plan != nil && interrupted {
		var held bool
		if e := q.row("select exists(select 1 from module_drain_work w join module_changes c on c.revision=w.revision where c.phase='DRAINING' and w.kind='TASK' and w.work_id=?)", id).Scan(&held); e != nil {
			return e
		}
		// The durable supervisor owns the cut-off and the final summary, even
		// after the dispatch worker exits or this process is interrupted.
		if held {
			return nil
		}
	}
	at := now()
	reason := "进程中断，操作可能已生效"
	if cancelled {
		reason = "取消时已发送，远端结果待核实"
	}
	_, err := q.exec("update node_action_targets set status='NEEDS_ATTENTION',finished_at=?,error_summary=? where task_id=? and status in ('DISPATCHING','ACCEPTED')", at, reason, id)
	if err != nil {
		return err
	}
	if interrupted && !cancelled {
		var pending int
		if err = q.row("select count(*) from node_action_targets where task_id=? and status='PENDING' and sent_at is null", id).Scan(&pending); err != nil {
			return err
		}
		if pending > 0 {
			// Only definitely unsent targets can run on another attempt. A STOP
			// policy will also inspect earlier outcomes before dispatching them.
			if _, err = q.exec(`update tasks set status='PENDING',updated_at=?,available_at=?,lease_owner=null,lease_expires_at=null,heartbeat_at=null
    where id=? and task_type='NODE_ACTION'`, at, at+250, id); err != nil {
				return err
			}
			return q.audit("node.action.recovered", "task", id, object{"unsent": pending})
		}
	}
	_, err = q.exec("update node_action_targets set status='CANCELLED',finished_at=?,error_summary='未发送' where task_id=? and status='PENDING'", at, id)
	if err != nil {
		return err
	}
	if e := q.settleBatches(id, cancelled); e != nil {
		return e
	}
	return q.summarizeNodeAction(id, cancelled, false)
}

func (q *request) summarizeNodeAction(id string, cancelled, review bool) error {
	rows, e := q.rows("select status,count(*) as total from node_action_targets where task_id=? group by status", id)
	if e != nil {
		return e
	}
	counts := map[string]int64{}
	var total int64
	for _, r := range rows {
		n := r["total"].(int64)
		counts[field(r, "status")] = n
		total += n
	}
	if review {
		if e = q.row("select cancel_requested_at is not null from tasks where id=?", id).Scan(&cancelled); e != nil {
			return e
		}
	}
	status, level, summary := "FAILED", "FAILURE", "设备动作未成功"
	switch {
	case counts["NEEDS_ATTENTION"] > 0:
		status, summary = "NEEDS_ATTENTION", "部分操作可能已生效，请核实设备结果"
	case total > 0 && counts["SUCCESS"] == total:
		status, level, summary = "SUCCESS", "NORMAL", ""
	case cancelled:
		status, level, summary = "CANCELLED", "WARNING", "已取消未发送的操作，已执行结果仍保留"
	case counts["SUCCESS"] > 0:
		status, level, summary = "PARTIAL_FAILED", "WARNING", "部分设备未成功执行"
	}
	at := now()
	result := object{"total": total, "success": counts["SUCCESS"], "failed": counts["FAILED"], "cancelled": counts["CANCELLED"], "needsAttention": counts["NEEDS_ATTENTION"]}
	var creator, name string
	e = q.row(`update tasks set status=?,updated_at=?,finished_at=coalesce(finished_at,?),lease_owner=null,lease_expires_at=null,error_summary=nullif(?,''),result_json=?
  where id=? and task_type='NODE_ACTION' returning created_by,name`, status, at, at, summary, encode(result), id).Scan(&creator, &name)
	if e != nil {
		return e
	}
	message := fmt.Sprintf("%s · 成功 %d，失败 %d，取消 %d，待核实 %d", name, counts["SUCCESS"], counts["FAILED"], counts["CANCELLED"], counts["NEEDS_ATTENTION"])
	key, title := "node-action/"+id, "节点动作已结束"
	if review {
		key += "/review"
		title = "节点动作已核实"
	}
	_, e = q.exec(`insert into operations_notices(id,user_id,event_key,title,message,href,level,created_at)
  select ?,u.id,?,?,?,?,?,? from users u where u.id=? and u.status='ACTIVE' and not exists(select 1 from system_settings s where s.key='access:user:'||u.id)
  on conflict(event_key,user_id) do update set message=excluded.message,level=excluded.level,created_at=excluded.created_at,read_at=null`,
		uuid.NewString(), key, title, message, "#/tasks/"+id, level, at, creator)
	if e != nil {
		return e
	}
	return q.audit("node.action.settled", "task", id, object{"status": status, "counts": result})
}

func (q *request) nodeTaskTargets(id string) ([]object, error) {
	rows, e := q.rows(`select operation_id as "operationId",node_id as "nodeId",node_name as "nodeName",type_id as "typeId",
 type_version as "typeVersion",capability_id as "capabilityId",capability_version as "version",status,
 queued_at as "queuedAt",sent_at as "sentAt",deadline_at as "deadlineAt",finished_at as "finishedAt",error_summary as "errorSummary",
 (select protocol from node_operation_routes f where f.operation_id=node_action_targets.operation_id) as protocol,
 (select transport_acked_at from node_operation_routes f where f.operation_id=node_action_targets.operation_id) as "transportAckedAt",
 (select progress from node_operation_routes f where f.operation_id=node_action_targets.operation_id) as progress,
 retry_task_id as "retryTaskId",result_json,resolution,resolved_by as "resolvedBy",resolved_at as "resolvedAt"
 from node_action_targets where task_id=? order by position`, id)
	if e != nil {
		return nil, e
	}
	evidence, e := q.rows(`select e.operation_id as "operationId",e.outcome,e.received_at as "receivedAt",e.disposition
 from node_receipt_evidence e join node_action_targets x on x.operation_id=e.operation_id
 where x.task_id=? order by e.received_at,e.operation_id`, id)
	if e != nil {
		return nil, e
	}
	receipts := map[string][]object{}
	for _, r := range evidence {
		op := field(r, "operationId")
		delete(r, "operationId")
		receipts[op] = append(receipts[op], r)
	}
	for _, r := range rows {
		r["receipts"] = append([]object{}, receipts[field(r, "operationId")]...)
		r["result"], e = parseObject(r["result_json"])
		if e != nil {
			return nil, e
		}
		delete(r, "result_json")
	}
	return rows, nil
}

func nodeTaskMetadata(row, payload object) {
	if action := obj(payload["nodeAction"]); action != nil && row["type"] == "NODE_ACTION" {
		if payload["sourceTaskId"] != nil {
			row["sourceTaskId"] = payload["sourceTaskId"]
		}
		if f := obj(at(action, "source", "flow")); f != nil {
			row["flowRunId"], row["flowNodeId"] = f["runId"], f["nodeId"]
		}
		row["nodeAction"] = selectFields(action, "name", "source", "capability", "policy")
	} else if source := obj(payload["nodeSource"]); source != nil && row["type"] == "COMMAND" {
		row["nodeSource"] = source
	}
}
