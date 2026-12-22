package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Yui100901/veyops/internal/schedule"
	"github.com/google/uuid"
	"net/http"
	"slices"
)

const activeScheduleRun = `select exists(select 1 from operation_schedule_runs r left join tasks t on t.id=r.task_id left join execution_flow_runs f on f.operation_schedule_run_id=r.id where r.schedule_id=? and (r.status='AWAITING_CONFIRMATION' or t.status in ('PENDING','RUNNING','CANCEL_REQUESTED') or f.status in ('QUEUED','RUNNING','WAITING','CANCEL_REQUESTED','WAITING_APPROVAL')))`

// Standalone has no HTTP dispatch. Canvas and linear plans share the slot CAS.
func (q *request) ordinarySchedules() string {
	if q.api.SharedGraph == nil {
		return "1=1"
	}
	expr := "json_type(v.definition_json,'$.canvas')='object'"
	if q.api.Database.Dialect == "postgres" {
		expr = "jsonb_typeof(v.definition_json::jsonb -> 'canvas')='object'"
	}
	return " not exists(select 1 from operation_plan_versions v where v.plan_id=operation_schedules.source_id and v.version=operation_schedules.source_version and " + expr + ")"
}

func (a *API) AdvanceOperationSchedules(ctx context.Context, at int64) error {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	if e != nil {
		return e
	}
	q := &request{Request: req, api: a}
	if _, e = q.exec("update operation_schedule_runs set status='SKIPPED',reason='等待人工确认超时' where status='AWAITING_CONFIRMATION' and confirmation_expires_at<=?", at); e != nil {
		return e
	}
	rows, e := q.rows("select id,revision,next_run_at,case when "+q.ordinarySchedules()+" then 0 else 1 end as canvas from operation_schedules where kind='OPERATION_PLAN' and status='ENABLED' and next_run_at<=? order by next_run_at,id limit 50", at)
	if e != nil {
		return e
	}
	var failures []error
	for _, r := range rows {
		if r["canvas"] == int64(1) && at-r["next_run_at"].(int64) <= 5000 {
			e = a.dispatchCanvasSlot(ctx, r)
		} else {
			_, e = q.jobTransaction(func() (any, error) { return nil, q.triggerSchedule(r, at) })
		}
		if e != nil {
			failures = append(failures, fmt.Errorf("schedule %v: %w", r["id"], e))
		}
	}
	return errors.Join(failures...)
}

// HTTP editors lock the actor during authorization, then the graph and
// finally the schedule. A background tick must take the owner lock before
// the graph as well or it can deadlock a concurrent edit by the owner.
func (q *request) lockScheduleGraph(id string) error {
	if q.api.Database.Dialect == "postgres" && id != "" {
		if _, e := q.exec("select id from users where id=(select owner_id from operation_schedules where id=?) for update", id); e != nil {
			return e
		}
	}
	return q.graphLock()
}

func (q *request) triggerSchedule(candidate object, at int64) error {
	id := field(candidate, "id")
	due := candidate["next_run_at"].(int64)
	if e := q.lockScheduleGraph(id); e != nil {
		return e
	}
	locked, e := q.exec("update operation_schedules set revision=revision where id=? and status='ENABLED' and next_run_at=? and revision=?", id, due, candidate["revision"])
	if e != nil {
		return e
	}
	count, e := locked.RowsAffected()
	if e != nil || count == 0 {
		return e
	}
	rows, e := q.rows("select * from operation_schedules where id=?", id)
	if e != nil {
		return e
	}
	r := rows[0]
	config, e := parseObject(r["config_json"])
	if e != nil {
		return e
	}
	approved, e := parseObject(r["approved_targets_json"])
	if e != nil {
		return e
	}
	var clock struct {
		Timing   schedule.Timing
		AnchorAt int64
	}
	if e = json.Unmarshal([]byte(field(r, "config_json")), &clock); e != nil {
		return e
	}
	run := uuid.NewString()
	var reason, task, expires, missed, next any
	snapshot := object{"name": r["name"], "ownerId": r["owner_id"], "sourceVersion": r["source_version"], "sourceId": r["source_id"], "kind": r["kind"], "revision": r["revision"], "targetIds": approved["ids"]}
	status := "SKIPPED"
	late := at-due > 5000
	nextAfter := due
	if late {
		nextAfter = at
	}
	following, timingErr := clock.Timing.Next(clock.AnchorAt, nextAfter)
	if following != 0 {
		next = following
	}
	switch {
	case timingErr != nil:
		status, reason = "FAILED", "计划时间配置无效"
	case late:
		reason, missed = "错过计划时间，已跳过停机或延迟期间的执行", at
	default:
		op, err := q.prepareScheduled(r, config, approved)
		if err != nil {
			var p *problem
			if !errors.As(err, &p) || p.status >= 500 {
				return err
			}
			status, reason = "FAILED", p.message
		} else {
			var active bool
			if e = q.row(activeScheduleRun, id).Scan(&active); e != nil {
				return e
			}
			names := []string{}
			if chain := obj(op.payload["operationChain"]); chain != nil {
				for _, v := range items(chain["nodes"]) {
					if atNode := obj(v); atNode["type"] == "COMMAND" {
						names = append(names, field(atNode, "name"))
					}
				}
			} else {
				for _, v := range items(op.payload["steps"]) {
					names = append(names, field(obj(v), "name"))
				}
			}
			snapshot["steps"] = names
			switch {
			case active:
				reason = "同一计划已有排队、执行中或待确认的任务"
			case config["requireConfirmation"] != false:
				status, expires = "AWAITING_CONFIRMATION", at+15*60000
			default:
				task, e = q.enqueueScheduled(r, due, op)
				if e != nil {
					return e
				}
				status = "QUEUED"
			}
		}
	}
	if _, e = q.exec("insert into operation_schedule_runs(id,schedule_id,scheduled_at,triggered_at,status,reason,task_id,confirmation_expires_at,snapshot_json,missed_until) values(?,?,?,?,?,?,?,?,?,?)", run, id, due, at, status, reason, task, expires, encode(snapshot), missed); e != nil {
		return e
	}
	if status == "FAILED" {
		_, e = q.exec("update operation_schedules set next_run_at=null,status='PAUSED',status_reason=?,updated_at=? where id=?", reason, at, id)
	} else {
		_, e = q.exec("update operation_schedules set next_run_at=?,updated_at=? where id=?", next, at, id)
	}
	if e != nil {
		return e
	}
	return q.audit("schedule.trigger", "operation-schedule", id, object{"runId": run, "scheduledAt": due, "taskId": task, "status": status})
}

func (q *request) enqueueScheduled(r object, due int64, op operationSubmission) (string, error) {
	op.confirmation = fmt.Sprintf("operation-schedule:%s:%d", field(r, "id"), due)
	owner := *q
	owner.user.ID = field(r, "owner_id")
	id, err := owner.enqueueOperation(op)
	if err == nil {
		q.enqueuedTask = true
	}
	return id, err
}

func (q *request) prepareScheduled(r, config, approved object) (operationSubmission, error) {
	return q.prepareSchedulePreview(r, config, approved, false)
}

func (q *request) prepareSchedulePreview(r, config, approved object, canvas bool) (operationSubmission, error) {
	var op operationSubmission
	var mustChange int
	e := q.row("update users set status=status where id=? and status='ACTIVE' and role in ('ADMIN','OPERATOR') and not exists(select 1 from system_settings where key='access:user:'||users.id) returning must_change_password", r["owner_id"]).Scan(&mustChange)
	if errors.Is(e, sql.ErrNoRows) {
		return op, reject(403, "计划负责人已没有运维执行权限")
	}
	if e != nil {
		return op, e
	}
	if e = q.graphLock(); e != nil {
		return op, e
	}
	if _, e = q.exec("update operation_plans set enabled=enabled where id=?", r["source_id"]); e != nil {
		return op, e
	}
	v, e := q.planVersion(field(r, "source_id"), r["source_version"])
	if e != nil {
		return op, e
	}
	d := obj(v["definition"])
	sel, e := parseTargetSelection(obj(config["target"]))
	if e != nil {
		return op, e
	}
	// The same resource row locks are used by Nest when changing a saved schedule.
	for _, id := range slices.Sorted(slices.Values(distinct(sel.GroupIDs))) {
		if _, e = q.exec("update server_groups set id=id where id=?", id); e != nil {
			return op, e
		}
	}
	ids := []string{}
	for _, id := range items(approved["ids"]) {
		s, ok := id.(string)
		if !ok {
			return op, reject(409, "计划目标快照无效")
		}
		ids = append(ids, s)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if _, e = q.exec("update servers set id=id where id=?", id); e != nil {
			return op, e
		}
	}
	creds, e := q.rows("select distinct credential_id from servers where id in("+q.listParam()+") order by credential_id", encode(ids))
	if e != nil {
		return op, e
	}
	for _, c := range creds {
		if _, e = q.exec("update credentials set status=status where id=?", c["credential_id"]); e != nil {
			return op, e
		}
	}
	targets, rule, e := q.resolveSelection(sel)
	if e != nil {
		return op, e
	}
	preview, e := targetPreview(targets, rule)
	if e != nil {
		return op, e
	}
	matched := make([]string, 0, len(targets))
	for _, h := range targets {
		matched = append(matched, h.ID)
	}
	slices.Sort(matched)
	if len(targets) == 0 || !slices.Equal(matched, ids) || approved["hash"] != preview["targetHash"] {
		return op, reject(409, "目标或 SSH 配置已变化，请重新预览确认")
	}
	// Recheck existing schedules when the slot fires and at confirmation.
	// Admission failures here pause the schedule and persist its reason.
	if e = q.checkOperationTargets(targets); e != nil {
		return op, e
	}
	if d["canvas"] != nil && mustChange != 0 {
		return op, reject(403, "计划负责人需要先修改密码")
	}
	if d["canvas"] != nil && q.api.SharedGraph != nil {
		if !canvas {
			return op, reject(409, "画布计划需要图执行器")
		}
		return op, nil
	}
	opts := object{"parameters": config["parameters"], "maxParallel": config["maxParallel"], "failurePolicy": config["failurePolicy"], "timeout": config["timeoutSeconds"]}
	op, e = q.prepareOperationPlan(d, opts, sel, targets, firstValue(config["strategy"], "PARALLEL"))
	if e != nil {
		return op, e
	}
	op.name, op.version = field(r, "name"), v["id"]
	if d["canvas"] != nil {
		digest := selectionHash([]any{v["id"], v["definition_json"], op.project, op.environment, op.payload})
		if r["id"] != nil && approved["canvasHash"] != digest {
			return op, reject(409, "画布命令、参数或工作区已变化，请重新预览确认")
		}
		approved["canvasHash"] = digest
	}
	return op, nil
}
