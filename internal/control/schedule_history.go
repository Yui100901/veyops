package control

import (
	"database/sql"
	"errors"
	"slices"

	"github.com/go-chi/chi/v5"
)

func (a *API) scheduleHistory(r chi.Router) {
	a.direct(r, "POST", "operation-schedules/{id}/canvas-slots/{revision}/{due}", 201, public, (*request).acceptCanvasSlot)
	a.scheduleEditRoutes(r)
	a.direct(r, "POST", "operation-schedules/{id}/runs/{runId}/approve", 201, operator, (*request).approveScheduleRun)
	a.route(r, "GET", "operation-schedules", 200, signed, func(q *request) (any, error) {
		where, args := "status<>'DELETED'", []any{}
		if q.user.Role != "ADMIN" {
			where += " and owner_id=?"
			args = append(args, q.user.ID)
		}
		rows, e := q.rows("select * from operation_schedules where "+where+" order by created_at desc,id limit 200", args...)
		if e != nil {
			return nil, e
		}
		return q.presentSchedules(rows)
	})
	a.route(r, "GET", "operation-schedules/{id}/runs", 200, signed, func(q *request) (any, error) {
		id, e := resourceParam(q, "id")
		if e != nil {
			return nil, e
		}
		var owner string
		e = q.row("select owner_id from operation_schedules where id=?", id).Scan(&owner)
		if errors.Is(e, sql.ErrNoRows) || e == nil && q.user.Role != "ADMIN" && owner != q.user.ID {
			return nil, reject(404, "定时运维计划不存在")
		}
		if e != nil {
			return nil, e
		}
		runs, e := q.scheduledRuns([]string{id}, false)
		if e != nil {
			return nil, e
		}
		if runs[id] == nil {
			return []object{}, nil
		}
		return runs[id], nil
	})
	for _, remove := range []bool{false, true} {
		method, path, status := "POST", "operation-schedules/{id}/disable", 201
		if remove {
			method, path, status = "DELETE", "operation-schedules/{id}", 200
		}
		a.route(r, method, path, status, operator, func(q *request) (any, error) {
			id, e := resourceParam(q, "id")
			if e != nil {
				return nil, e
			}
			state, reason, action := "DISABLED", "计划已关闭", "schedule.disable"
			if remove {
				state, reason, action = "DELETED", "计划已删除", "schedule.delete"
			}
			if e := q.graphLock(); e != nil {
				return nil, e
			}
			rows, e := q.rows("update operation_schedules set status=?,next_run_at=null,status_reason=null,revision=revision+1,updated_at=? where id=? and status<>'DELETED' and (owner_id=? or ?='ADMIN') returning *", state, now(), id, q.user.ID, q.user.Role)
			if e != nil {
				return nil, e
			}
			if len(rows) == 0 {
				return nil, reject(404, "定时运维计划不存在")
			}
			if _, e = q.exec("update operation_schedule_runs set status='SKIPPED',reason=? where schedule_id=? and status='AWAITING_CONFIRMATION'", reason, id); e != nil {
				return nil, e
			}
			if e = q.audit(action, "operation-schedule", id, nil); e != nil {
				return nil, e
			}
			if remove {
				return success(), nil
			}
			shown, e := q.presentSchedules(rows)
			if e != nil {
				return nil, e
			}
			return shown[0], nil
		})
	}
}

func (q *request) presentSchedules(rows []object) ([]object, error) {
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, field(r, "id"))
	}
	runs, e := q.scheduledRuns(ids, true)
	if e != nil {
		return nil, e
	}
	out := make([]object, 0, len(rows))
	for _, r := range rows {
		config, e := parseObject(r["config_json"])
		if e != nil {
			return nil, e
		}
		delete(config, "anchorAt")
		if config["failurePolicy"] != nil && (config["strategy"] == nil || config["strategy"] == "PARALLEL") && (r["kind"] == "COMMAND" || r["kind"] == "OPERATION_PLAN") {
			config["failurePolicy"] = "CONTINUE"
		}
		for _, key := range []string{"id", "name", "kind", "status"} {
			config[key] = r[key]
		}
		for to, from := range map[string]string{"sourceId": "source_id", "sourceVersion": "source_version", "ownerId": "owner_id", "statusReason": "status_reason", "nextRunAt": "next_run_at", "createdAt": "created_at", "updatedAt": "updated_at"} {
			config[to] = r[from]
		}
		approved, e := parseObject(r["approved_targets_json"])
		if e != nil {
			return nil, e
		}
		config["approvedTargetIds"] = approved["ids"]
		config["lastRun"] = nil
		if list := runs[field(r, "id")]; len(list) > 0 {
			config["lastRun"] = list[0]
		}
		out = append(out, config)
	}
	return out, nil
}

// Fetch only the last occurrence for each schedule card, or the 200 most recent
// for a history page. Graph executions are loaded together for the visible runs.
func (q *request) scheduledRuns(ids []string, latest bool) (map[string][]object, error) {
	out := map[string][]object{}
	if len(ids) == 0 {
		return out, nil
	}
	query := "select r.*,u.username as owner,t.status as task_status,t.error_summary,t.deleted_at from operation_schedule_runs r join operation_schedules s on s.id=r.schedule_id join users u on u.id=s.owner_id left join tasks t on t.id=r.task_id where r.schedule_id in (" + q.listParam() + ")"
	if latest {
		query += " and r.id=(select r2.id from operation_schedule_runs r2 where r2.schedule_id=r.schedule_id order by r2.scheduled_at desc,r2.id limit 1)"
	}
	rows, e := q.rows(query+" order by r.scheduled_at desc,r.id limit 200", encode(ids))
	if e != nil {
		return nil, e
	}
	occurrences := make([]string, 0, len(rows))
	for _, r := range rows {
		occurrences = append(occurrences, field(r, "id"))
	}
	if len(occurrences) == 0 {
		return out, nil
	}
	flows, e := q.rows("select operation_schedule_run_id as occurrence,id,project_id,execution_server_id,status,deleted_at from execution_flow_runs where operation_schedule_run_id in ("+q.listParam()+") order by created_at,id", encode(occurrences))
	if e != nil {
		return nil, e
	}
	byID := map[string][]object{}
	for _, f := range flows {
		k := field(f, "occurrence")
		byID[k] = append(byID[k], f)
	}
	for _, r := range rows {
		snapshot, e := parseObject(r["snapshot_json"])
		if e != nil {
			return nil, e
		}
		v := object{}
		for _, key := range []string{"name", "ownerId", "sourceId", "sourceVersion", "kind", "targetIds", "steps"} {
			if value, ok := snapshot[key]; ok {
				v[key] = value
			}
		}
		for dest, src := range map[string]string{"id": "id", "scheduleId": "schedule_id", "scheduledAt": "scheduled_at", "triggeredAt": "triggered_at", "ownerName": "owner", "taskId": "task_id", "confirmationExpiresAt": "confirmation_expires_at", "missedUntil": "missed_until"} {
			v[dest] = r[src]
		}
		if r["deleted_at"] != nil {
			v["taskId"] = nil
		}
		v["reason"] = firstValue(r["error_summary"], r["reason"])
		v["status"] = firstValue(r["task_status"], r["status"])
		frows := byID[field(r, "id")]
		visible := []object{}
		if len(frows) > 0 {
			states := []string{}
			for _, f := range frows {
				states = append(states, field(f, "status"))
				if f["deleted_at"] == nil {
					visible = append(visible, object{"id": f["id"], "projectId": f["project_id"], "serverId": f["execution_server_id"], "status": f["status"]})
				}
			}
			v["status"] = scheduledGraphStatus(states)
		}
		v["graphRuns"] = visible
		k := field(r, "schedule_id")
		out[k] = append(out[k], v)
	}
	return out, nil
}

func scheduledGraphStatus(states []string) string {
	if len(states) == 0 {
		return ""
	}
	all := func(s string) bool { return !slices.ContainsFunc(states, func(v string) bool { return v != s }) }
	switch {
	case all("QUEUED"):
		return "QUEUED"
	case slices.ContainsFunc(states, func(v string) bool {
		return slices.Contains([]string{"QUEUED", "RUNNING", "WAITING", "CANCEL_REQUESTED", "WAITING_APPROVAL"}, v)
	}):
		return "RUNNING"
	case all("SUCCESS"):
		return "SUCCESS"
	case all("CANCELLED"):
		return "CANCELLED"
	case slices.Contains(states, "SUCCESS"):
		return "PARTIAL_FAILED"
	default:
		return "FAILED"
	}
}
