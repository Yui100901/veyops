package control

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/Yui100901/veyops/internal/taskworker"
)

// Store the work set and stop every producer in the same transaction that
// removes admissions. Receipt verification still uses the original route,
// grant, credential version, operation ID and deadline.
func (q *request) beginDrain(c *moduleChange) error {
	for _, v := range c.Impact.Items {
		if v.Kind != "RUN" && v.Kind != "TASK" {
			continue
		}
		if _, e := q.exec("insert into module_drain_work(revision,kind,work_id) values(?,?,?)", c.Revision, v.Kind, v.ID); e != nil {
			return e
		}
	}
	for _, v := range c.Impact.Items {
		if e := q.pauseModuleItem(c, v); e != nil {
			return e
		}
	}
	return nil
}
func (q *request) pauseModuleItem(c *moduleChange, v moduleItem) error {
	var e error
	at, id := c.Created, v.ID
	const why = "模块停用，请重新核对授权和计划后手动启用"
	switch v.Kind {
	case "TRIGGER":
		_, e = q.exec("update execution_graph_triggers set enabled=0,next_at=null,source_error=?,updated_at=? where id=? and enabled=1", why, at, id)
		if e == nil {
			_, e = q.exec("update execution_graph_trigger_events set status='SKIPPED',finished_at=?,error=? where trigger_id=? and status='PENDING'", at, why, id)
		}
	case "PROPERTY_RULE":
		_, e = q.exec("update property_rules set enabled=0,revision=revision+1,updated_at=? where id=? and enabled=1", at, id)
		if e == nil {
			_, e = q.exec(`update property_rule_states set revision=(select revision from property_rules where id=?),
 state_json=?,expires_at=0,next_at=0 where rule_id=?`, id, encode(propertyWindow{Status: "DISABLED", Reason: "DISABLED"}), id)
		}
	case "SUBSCRIPTION":
		_, e = q.exec("update resource_event_consumers set enabled=0,revision=revision+1,created_at=? where id=? and enabled=1", at, id)
		if e == nil {
			_, e = q.exec("update resource_event_deliveries set status='SUPPRESSED',updated_at=?,reason=? where consumer_id=? and status in ('PENDING','RETRY')", at, why, id)
		}
	case "SCHEDULE":
		_, e = q.exec("update operation_schedules set status='PAUSED',status_reason=?,next_run_at=null,revision=revision+1,updated_at=? where id=? and status='ENABLED'", why, at, id)
		if e == nil {
			_, e = q.exec("update operation_schedule_runs set status='SKIPPED',reason=? where schedule_id=? and status='AWAITING_CONFIRMATION'", why, id)
		}
	case "PROTECTION":
		_, e = q.exec("update service_protection_configs set next_at=null,cleanup_at=null,revision=revision+1,updated_at=? where service_id=? and (next_at is not null or cleanup_at is not null)", at, id)
	case "RUN":
		_, e = q.exec("update execution_flow_runs set status='CANCEL_REQUESTED' where id=? and status in ("+liveModuleRuns+")", id)
	case "TASK":
		return q.holdModuleTask(c, v)
	}
	return e
}

func (q *request) holdModuleTask(c *moduleChange, v moduleItem) error {
	var kind, status string
	e := q.row("update tasks set updated_at=? where id=? and status=? returning task_type,status", c.Created, v.ID, v.Status).Scan(&kind, &status)
	if errors.Is(e, sql.ErrNoRows) {
		return reject(409, "任务进度已变化，请重新预检")
	}
	if e != nil {
		return e
	}
	if kind == "NODE_ACTION" {
		// Never restore unsent work. Do not convert an accepted command to a
		// cancellation: the original operation can still finish over the wire.
		_, e = q.exec(`update node_action_targets set status='CANCELLED',finished_at=?,error_summary='模块停用，未发送'
 where task_id=? and status='PENDING' and sent_at is null`, c.Created, v.ID)
		if e != nil {
			return e
		}
		_, e = q.exec(`update node_action_targets set deadline_at=? where task_id=? and status in (`+inFlightTargets+`) and deadline_at>?`, c.Deadline, v.ID, c.Deadline)
		if e != nil {
			return e
		}
		if status == "PENDING" {
			return q.finishModuleDevice(v.ID, c.Created)
		}
		return nil
	}
	if status == "PENDING" {
		_, e = q.exec("update tasks set status='CANCELLED',cancel_requested_at=?,finished_at=?,error_summary='模块停用，未派发' where id=?", c.Created, c.Created, v.ID)
		if e == nil {
			_, e = q.exec("update task_targets set status='CANCELLED',finished_at=? where task_id=? and status='PENDING'", c.Created, v.ID)
		}
		if e == nil && kind == "COMMAND" {
			e = q.api.SettleCommandBatches(q.Context(), q.tx, v.ID, true)
		}
	} else {
		_, e = q.exec("update tasks set status='CANCEL_REQUESTED',cancel_requested_at=coalesce(cancel_requested_at,?) where id=?", c.Created, v.ID)
	}
	return e
}
func (q *request) finishModuleDevice(id string, stamp int64) error {
	rows, e := q.rows("select operation_id from node_action_targets where task_id=? and status in ("+inFlightTargets+") and deadline_at<=?", id, stamp)
	if e != nil {
		return e
	}
	for _, r := range rows {
		if e = q.markNodeUnknown(field(r, "operation_id"), "模块排空超时，需核实实际状态"); e != nil {
			return e
		}
	}
	var waiting, cancelled int
	e = q.row(`select count(case when status in (`+inFlightTargets+`) then 1 end),count(case when status='CANCELLED' then 1 end)
 from node_action_targets where task_id=?`, id).Scan(&waiting, &cancelled)
	if e != nil || waiting > 0 {
		return e
	}
	if e = q.settleBatches(id, cancelled > 0); e != nil {
		return e
	}
	return q.summarizeNodeAction(id, cancelled > 0, false)
}
func (q *request) drainPass(c *moduleChange, worker *taskworker.Queue) (bool, error) {
	ctx := q.Context()
	// The runner only reconciles runs already marked cancelled. It never
	// dispatches a fresh step, including cleanup, on a disabled provider.
	active, e := q.rows(`select r.id from execution_flow_runs r join module_drain_work d on d.work_id=r.id
 where d.revision=? and d.kind='RUN' and r.status='CANCEL_REQUESTED' order by r.created_at desc`, c.Revision)
	if e != nil {
		return false, e
	}
	for _, r := range active {
		if e = q.api.graphRunner().DrainCancelled(ctx, field(r, "id")); e != nil {
			return false, e
		}
	}
	var done bool
	_, e = q.jobTransaction(func() (any, error) {
		if err := q.ownerGuard(ctx, q.tx); err != nil {
			return nil, err
		}
		lock := ""
		if q.api.Database.Dialect == "postgres" {
			lock = " for update of t"
		}
		rows, err := q.rows(`select t.id,t.task_type from tasks t join module_drain_work d on d.work_id=t.id
 where d.revision=? and d.kind='TASK' and t.status in (`+liveModuleTasks+`) order by t.id`+lock, c.Revision)
		if err != nil {
			return nil, err
		}
		stamp := now()
		for _, r := range rows {
			id, kind := field(r, "id"), field(r, "task_type")
			if kind == "NODE_ACTION" {
				if err = q.finishModuleDevice(id, stamp); err != nil {
					return nil, err
				}
			} else if stamp >= c.Deadline {
				if err = worker.FinishDrain(ctx, q.tx, id, kind); err != nil {
					return nil, err
				}
			}
		}
		var remaining int64
		err = q.row(`select count(*) from module_drain_work d where revision=? and
 ((kind='TASK' and exists(select 1 from tasks t where t.id=d.work_id and t.status in (`+liveModuleTasks+`))) or
 (kind='RUN' and exists(select 1 from execution_flow_runs r where r.id=d.work_id and r.status in (`+liveModuleRuns+`))))`, c.Revision).Scan(&remaining)
		done = remaining == 0
		return nil, err
	})
	return done, e
}
func (q *request) ownerGuard(ctx context.Context, tx *sql.Tx) error {
	if q.api.moduleOwner != nil {
		return q.api.moduleOwner(ctx, tx)
	}
	return nil
}
func (c *moduleChange) includes(id string) bool { return slices.Contains(c.Impact.Affected, id) }
