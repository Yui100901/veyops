package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

type nodeBatch struct {
	Number   int  `json:"number"`
	First    int  `json:"first"`
	Size     int  `json:"size"`
	Canary   bool `json:"canary"`
	Required int  `json:"successPercent"`
}

func (p nodeActionPolicy) batches(total int) []nodeBatch {
	if p.Strategy != "BATCHED" || p.BatchSize < 1 {
		return nil
	}
	out := []nodeBatch{}
	for pos := 0; pos < total; {
		b := nodeBatch{Number: len(out) + 1, First: pos + 1, Size: min(p.BatchSize, total-pos), Required: p.SuccessPercent}
		if pos == 0 && p.Canary {
			b.Canary = true
			b.Size = 1
			b.Required = 100
		}
		out = append(out, b)
		pos += b.Size
	}
	return out
}

func (q *request) createBatches(id string, batches []nodeBatch) error {
	for _, b := range batches {
		if _, e := q.exec(`insert into node_action_batches(task_id,sequence,first_position,planned,canary,success_percent)
 values(?,?,?,?,?,?)`, id, b.Number, b.First-1, b.Size, nodeBit(b.Canary), b.Required); e != nil {
			return e
		}
	}
	return nil
}

func (q *request) nodeBatches(id string) ([]object, error) {
	return q.rows(`select b.sequence as "number",b.first_position+1 as "first",b.planned as size,b.canary,b.success_percent as "successPercent",
 b.status,b.reason,b.started_at as "startedAt",b.decided_at as "decidedAt",
 case when b.decided_at is null then sum(case when t.status='SUCCESS' then 1 else 0 end) else b.successful end as successful,
 case when b.decided_at is null then sum(case when t.status='FAILED' then 1 else 0 end) else b.failed end as failed,
 case when b.decided_at is null then sum(case when t.status='NEEDS_ATTENTION' then 1 else 0 end) else b.uncertain end as uncertain,
 case when b.decided_at is null then sum(case when t.status='CANCELLED' then 1 else 0 end) else b.cancelled end as cancelled
 from node_action_batches b join node_action_targets t on t.task_id=b.task_id and t.position>=b.first_position and t.position<b.first_position+b.planned
 where b.task_id=? group by b.task_id,b.sequence order by b.sequence`, id)
}

type batchCounts struct{ success, failed, unknown, cancelled, pending, active int }

func countBatch(rows []object) batchCounts {
	var c batchCounts
	for _, r := range rows {
		switch r["status"] {
		case "SUCCESS":
			c.success++
		case "FAILED":
			c.failed++
		case "PENDING":
			c.pending++
		case "CANCELLED":
			c.cancelled++
		case "DISPATCHING", "ACCEPTED":
			c.active++
		default:
			c.unknown++
		}
	}
	return c
}

// Decisions use the original roster as denominator. A manual resolution can
// change the task summary but cannot reopen a closed batch.
func (c batchCounts) verdict(b nodeBatch, stop bool) (string, string) {
	switch {
	case c.unknown > 0:
		return "PAUSED", "存在已发未明的操作，核实后也不会自动继续"
	case c.cancelled > 0:
		return "STOPPED", "批次内有未发送的目标"
	case c.failed > 0 && b.Canary:
		return "STOPPED", "首台验证未通过"
	case c.failed > 0 && stop:
		return "STOPPED", "遇到失败，按策略停止"
	case c.pending+c.active > 0:
		return "RUNNING", ""
	case c.success*100 < b.Size*b.Required:
		return "STOPPED", fmt.Sprintf("成功 %d/%d，未达到 %d%%", c.success, b.Size, b.Required)
	default:
		return "PASSED", ""
	}
}

func (q *request) decideBatch(id string, b nodeBatch, c batchCounts, state, reason string) error {
	at := now()
	changed, e := q.exec(`update node_action_batches set status=?,reason=?,successful=?,failed=?,uncertain=?,cancelled=?,decided_at=?
 where task_id=? and sequence=? and decided_at is null`, state, reason, c.success, c.failed, c.unknown, c.cancelled, at, id, b.Number)
	if e != nil {
		return e
	}
	if n, e := changed.RowsAffected(); e != nil || n == 0 {
		return e
	}
	return q.audit("node.action.batch.decided", "task", id, object{"batch": b.Number, "status": state, "success": c.success, "planned": b.Size, "required": b.Required, "unknown": c.unknown, "failed": c.failed, "cancelled": c.cancelled, "reason": reason})
}

// runBatchGate owns the task lease while opening a batch or recording its
// irreversible decision. Every dispatch separately checks actor and route.
func (q *request) runBatchGate(w nodeWork, b nodeBatch) ([]object, bool, error) {
	id := w.job.ID
	var status string
	e := q.row(`select status from node_action_batches where task_id=? and sequence=? and first_position=? and planned=? and canary=? and success_percent=?`, id, b.Number, b.First-1, b.Size, nodeBit(b.Canary), b.Required).Scan(&status)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, false, reject(409, "批次计划与快照不匹配")
	}
	if e != nil {
		return nil, false, e
	}
	if status == "PASSED" {
		return nil, true, nil
	}
	if status != "RUNNING" && status != "PENDING" {
		return nil, false, nil
	}
	rows, e := q.rows("select operation_id,gateway_id,status from node_action_targets where task_id=? and position>=? and position<? order by position", id, b.First-1, b.First-1+b.Size)
	if e != nil {
		return nil, false, e
	}
	if len(rows) != b.Size {
		return nil, false, reject(409, "批次目标数不匹配")
	}
	c := countBatch(rows)
	state, reason := c.verdict(b, w.action.Policy.FailurePolicy == "STOP")
	if state == "RUNNING" {
		if c.active > 0 {
			return nil, false, errors.New("batch has operations from a previous lease")
		}
		if e = q.authorizeNodeDispatch(w); e != nil {
			var issue *problem
			if !errors.As(e, &issue) {
				return nil, false, e
			}
			state, reason = "STOPPED", "批次放行前授权复核未通过"
		} else {
			if status == "PENDING" {
				if _, e = q.exec("update node_action_batches set started_at=?,status='RUNNING' where task_id=? and sequence=?", now(), id, b.Number); e != nil {
					return nil, false, e
				}
				if e = q.audit("node.action.batch.opened", "task", id, object{"batch": b.Number, "first": b.First, "planned": b.Size, "canary": b.Canary}); e != nil {
					return nil, false, e
				}
			}
			return slices.DeleteFunc(rows, func(r object) bool { return r["status"] != "PENDING" }), true, nil
		}
	}
	if state != "PASSED" {
		if _, e = q.exec("update node_action_targets set status='CANCELLED',finished_at=?,error_summary=? where task_id=? and status='PENDING' and sent_at is null", now(), reason, id); e != nil {
			return nil, false, e
		}
		c.cancelled += c.pending
	}
	return nil, state == "PASSED", q.decideBatch(id, b, c, state, reason)
}

func (a *API) runDeviceBatches(ctx context.Context, w nodeWork, total int) error {
	for _, b := range w.action.Policy.batches(total) {
		for {
			var pending []object
			var pass bool
			err := w.change(ctx, func(tx *sql.Tx) error {
				q := a.recoveryRequest(ctx)
				q.tx = tx
				var e error
				pending, pass, e = q.runBatchGate(w, b)
				return e
			})
			if err != nil {
				var issue *problem
				if errors.As(err, &issue) {
					return a.stopNodeTargets(ctx, w, "批次快照不可用", true)
				}
				return err
			}
			if !pass {
				return nil
			}
			if len(pending) == 0 {
				break
			}
			if err = a.runNodeWindow(ctx, w, pending); err != nil {
				return err
			}
		}
	}
	return nil
}

// Also handle cancellation before claim, lease recovery after the final
// receipt and batches that were never released. Do not rewrite prior gates.
func (q *request) settleBatches(id string, cancelled bool) error {
	rows, e := q.rows(`select sequence,first_position,planned,canary,success_percent,status from node_action_batches where task_id=? and decided_at is null order by sequence`, id)
	if e != nil || len(rows) == 0 {
		return e
	}
	targets, e := q.rows("select status from node_action_targets where task_id=? order by position", id)
	if e != nil {
		return e
	}
	var payload string
	if e = q.row("select payload_json from tasks where id=?", id).Scan(&payload); e != nil {
		return e
	}
	var p struct {
		Action deviceAction `json:"nodeAction"`
	}
	if e = json.Unmarshal([]byte(payload), &p); e != nil {
		return e
	}
	stop := p.Action.Policy.FailurePolicy == "STOP"
	for _, r := range rows {
		b := nodeBatch{int(r["sequence"].(int64)), int(r["first_position"].(int64)) + 1, int(r["planned"].(int64)), r["canary"] == int64(1), int(r["success_percent"].(int64))}
		if b.First < 1 || b.First-1+b.Size > len(targets) {
			return errors.New("invalid batch snapshot")
		}
		c := countBatch(targets[b.First-1 : b.First-1+b.Size])
		state, reason := c.verdict(b, stop)
		if r["status"] == "PENDING" || cancelled && state != "PAUSED" {
			state, reason = "CANCELLED", "前序批次未放行"
			if cancelled {
				reason = "任务已取消"
			}
		}
		if e = q.decideBatch(id, b, c, state, reason); e != nil {
			return e
		}
	}
	return nil
}
