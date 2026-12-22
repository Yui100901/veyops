package control

import (
	"database/sql"
	"encoding/json"
	"errors"
)

func (q *request) approveScheduleRun() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	run, err := resourceParam(q, "runId")
	if err != nil {
		return nil, err
	}
	body, err := q.body("confirmed")
	if err != nil {
		return nil, err
	}
	if body["confirmed"] != true {
		return nil, reject(400, "请确认本次定时运维执行")
	}

	var pauseReason string
	result, err := q.write(operator, false, func(q *request) (any, error) {
		if err := q.lockScheduleGraph(id); err != nil {
			return nil, err
		}
		rows, err := q.rows("update operation_schedules set revision=revision where id=? and status<>'DELETED' and (owner_id=? or ?='ADMIN') returning *", id, q.user.ID, q.user.Role)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, reject(404, "定时运维计划不存在")
		}
		row := rows[0]
		var ordinary bool
		if err = q.row("select kind='OPERATION_PLAN' and "+q.ordinarySchedules()+" from operation_schedules where id=?", id).Scan(&ordinary); err != nil {
			return nil, err
		}
		if !ordinary {
			if q.api.SharedGraph == nil || q.api.SharedGraph.Proxy == nil {
				return nil, reject(503, "原计划执行服务不可用")
			}
			return graphInvocation{q.raw}, nil
		}

		var due int64
		var raw string
		err = q.row("update operation_schedule_runs set status=status where schedule_id=? and id=? and status='AWAITING_CONFIRMATION' and confirmation_expires_at>? returning scheduled_at,snapshot_json", id, run, now()).Scan(&due, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(409, "此执行已超时、被处理或计划已变化")
		}
		if err != nil {
			return nil, err
		}
		var snapshot struct{ Revision int64 }
		if err = json.Unmarshal([]byte(raw), &snapshot); err != nil {
			return nil, err
		}
		if row["status"] != "ENABLED" || row["revision"] != snapshot.Revision {
			return nil, reject(409, "此执行已超时、被处理或计划已变化")
		}
		config, err := parseObject(row["config_json"])
		if err != nil {
			return nil, err
		}
		approved, err := parseObject(row["approved_targets_json"])
		if err != nil {
			return nil, err
		}
		op, err := q.prepareScheduled(row, config, approved)
		if err != nil {
			var p *problem
			if !errors.As(err, &p) || p.status >= 500 {
				return nil, err
			}
			pauseReason = p.message
			return nil, q.pauseScheduleApproval(id, run, pauseReason)
		}
		task, err := q.enqueueScheduled(row, due, op)
		if err != nil {
			return nil, err
		}
		// A slow target check can outlive the window. Roll back the task with the approval.
		var queued string
		err = q.row("update operation_schedule_runs set status='QUEUED',task_id=? where id=? and status='AWAITING_CONFIRMATION' and confirmation_expires_at>? returning id", task, run, now()).Scan(&queued)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(409, "此执行已超时、被处理或计划已变化")
		}
		if err != nil {
			return nil, err
		}
		return object{"taskId": task}, q.audit("schedule.approve", "operation-schedule", id, object{"runId": run, "taskId": task})
	})
	if err == nil && pauseReason != "" {
		return nil, reject(409, pauseReason)
	}
	return result, err
}

func (q *request) pauseScheduleApproval(id, run, reason string) error {
	if _, err := q.exec("update operation_schedule_runs set status='FAILED',reason=? where id=?", reason, run); err != nil {
		return err
	}
	if _, err := q.exec("update operation_schedules set status='PAUSED',status_reason=?,next_run_at=null,updated_at=? where id=?", reason, now(), id); err != nil {
		return err
	}
	if _, err := q.exec("update operation_schedule_runs set status='SKIPPED',reason=? where schedule_id=? and status='AWAITING_CONFIRMATION'", reason, id); err != nil {
		return err
	}
	return q.audit("schedule.approval-paused", "operation-schedule", id, object{"runId": run})
}
