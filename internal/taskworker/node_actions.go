package taskworker

import (
	"context"
	"database/sql"
	"time"
)

// Device work shares task leases, cancellation and capacity with the regular
// worker. It can never fall through to SSH dispatch or step settlement.
type NodeActions interface {
	RunNodeAction(ctx context.Context, job *Job, change NodeChange) error
	SettleNodeAction(ctx context.Context, tx *sql.Tx, id string, cancelled, interrupted bool) error
}
type NodeChange func(context.Context, func(*sql.Tx) error) error

func (q *Queue) nodeTask() string {
	if q.NodeActions == nil || !q.Plan.Allows("task", "NODE_ACTION") {
		return "false"
	}
	marker := "json_type(payload_json,'$.nodeAction')='object'"
	if q.db.Dialect == "postgres" {
		marker = "jsonb_typeof(payload_json::jsonb->'nodeAction')='object'"
	}
	gate := ""
	if q.Plan != nil {
		for _, transport := range []struct{ module, send, receive string }{{"https", "GATEWAY", "HTTPS"}, {"mqtt", "MQTT", "MQTT"}, {"wss", "WSS", "WSS"}} {
			if !q.Plan.Has(transport.module) {
				gate += " and not exists(select 1 from node_action_targets t join node_operation_routes r on t.operation_id=r.operation_id where t.task_id=tasks.id and (r.protocol='" + transport.send + "' or r.receipt_protocol='" + transport.receive + "'))"
			}
		}
	}
	// A payload alone can never turn a user submission into graph work.
	source := "(origin='USER' and idempotency_key not like 'node-action:flow-%')"
	if q.Plan.Has("flows") {
		source += " or (origin='FLOW' and exists(select 1 from execution_node_runs n join execution_flow_runs r on n.run_id=r.id join project_grant_usage u on u.task_id=n.task_id join project_resource_grants p on p.id=u.grant_id and p.project_id=r.project_id where n.task_id=tasks.id and n.node_type='RESOURCE_ACTION' and n.status='WAITING' and r.deleted_at is null and r.project_id=tasks.project_id and r.created_by=tasks.created_by and u.subject_id=r.created_by and u.source in ('FLOW','RULE') and tasks.idempotency_key='node-action:flow-'||n.id))"
	}
	return `(task_type='NODE_ACTION' and (` + source + `) and deleted_at is null and idempotency_key like 'node-action:%' and ` + marker + `
 ` + gate + ` and exists(select 1 from node_action_targets d where d.task_id=tasks.id)
 and not exists(select 1 from task_targets x where x.task_id=tasks.id))`
}

// Admission is FIFO per device. Wait for all earlier conflicting work before
// spending a job slot. An unrelated device need not wait for a busy gateway.
const nodeReady = `(task_type='NODE_ACTION' and exists(select 1 from node_action_targets d where d.task_id=tasks.id and d.status='PENDING')
 and not exists(select 1 from node_action_targets d join node_action_targets prev on prev.node_id=d.node_id and prev.task_id<>d.task_id
 where d.task_id=tasks.id and d.status='PENDING' and (prev.status in ('DISPATCHING','ACCEPTED')
 or (prev.status='PENDING' and (prev.queued_at<d.queued_at or (prev.queued_at=d.queued_at and prev.operation_id<d.operation_id)))))
 and not exists(select 1 from node_action_targets d join node_action_targets prev on prev.gateway_id=d.gateway_id and prev.external_id=d.external_id
 where d.task_id=tasks.id and d.status='PENDING' and prev.task_id<>d.task_id and prev.status in ('DISPATCHING','ACCEPTED')))`

func (h *Host) runNodeJob(ctx context.Context, j *Job) {
	q := h.queue
	change := func(ctx context.Context, fn func(*sql.Tx) error) error {
		return q.change(ctx, j, false, func(tx *sql.Tx, _ string) error { return fn(tx) })
	}
	err := q.NodeActions.RunNodeAction(ctx, j, change)
	cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Lost ownership is deliberately left to the new recovery owner.
	_ = q.change(cleanup, j, true, func(tx *sql.Tx, status string) error {
		return q.NodeActions.SettleNodeAction(cleanup, tx, j.ID, status == "CANCEL_REQUESTED", err != nil)
	})
}
