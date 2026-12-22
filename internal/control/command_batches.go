package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type commandBatchState struct {
	stop    bool
	batches []nodeBatch
	rows    []object
	targets []object
}

func (s commandBatchState) counts(b nodeBatch) batchCounts {
	return countBatch(s.targets[b.First-1 : b.First-1+b.Size])
}

func (s commandBatchState) details() []object {
	for i, b := range s.batches {
		row := s.rows[i]
		if row["decidedAt"] == nil {
			c := s.counts(b)
			row["successful"], row["failed"], row["cancelled"], row["uncertain"] = c.success, c.failed, c.cancelled, c.unknown
		}
	}
	return s.rows
}

// Queue timestamps are ordered per server, not across servers. Use only the
// confirmed payload order for the preview, worker gate, history and recovery.
func (q *request) commandBatches(id string) (commandBatchState, error) {
	var s commandBatchState
	rows, e := q.rows(`select sequence as "number",first_position+1 as "first",planned as size,canary,success_percent as "successPercent",
        status,reason,started_at as "startedAt",decided_at as "decidedAt",successful,failed,uncertain,cancelled
        from node_action_batches where task_id=? order by sequence`, id)
	if e != nil || len(rows) == 0 {
		return s, e
	}
	var raw string
	if e = q.row("select payload_json from tasks where id=? and task_type='COMMAND'", id).Scan(&raw); e != nil {
		return s, e
	}
	var p struct {
		Targets                 []sshTarget
		CommandBatch            nodeActionPolicy
		Strategy, FailurePolicy string
		MaxParallel             int
	}
	invalid := errors.New("命令批次与已确认的目标或策略不一致")
	if json.Unmarshal([]byte(raw), &p) != nil || p.Strategy != "BATCHED" || p.Strategy != p.CommandBatch.Strategy || !p.CommandBatch.valid(true) || p.MaxParallel != p.CommandBatch.MaxParallel || p.FailurePolicy != p.CommandBatch.FailurePolicy || len(p.Targets) == 0 || len(p.Targets) > 100 {
		return s, invalid
	}
	s.batches = p.CommandBatch.batches(len(p.Targets))
	if len(rows) != len(s.batches) {
		return s, invalid
	}
	s.stop = p.FailurePolicy == "STOP"
	s.rows = rows
	for i, b := range s.batches {
		r := rows[i]
		if r["number"] != int64(b.Number) || r["first"] != int64(b.First) || r["size"] != int64(b.Size) || r["canary"] != int64(nodeBit(b.Canary)) || r["successPercent"] != int64(b.Required) {
			return s, invalid
		}
	}
	targets, e := q.rows("select server_id,status from task_targets where task_id=?", id)
	if e != nil {
		return s, e
	}
	if len(targets) != len(p.Targets) {
		return s, invalid
	}
	byID := map[string]object{}
	for _, row := range targets {
		if row["status"] == "RUNNING" {
			row["status"] = "DISPATCHING"
		}
		byID[field(row, "server_id")] = row
	}
	for _, t := range p.Targets {
		row := byID[t.ID]
		if row == nil {
			return s, invalid
		}
		s.targets = append(s.targets, row)
		delete(byID, t.ID)
	}
	return s, nil
}

// AdvanceCommandBatch always runs in the lease-owner transaction after a
// live authorization check, and only after previously admitted targets drain.
func (a *API) AdvanceCommandBatch(ctx context.Context, tx *sql.Tx, id string, offset int) (int, error) {
	q := a.recoveryRequest(ctx)
	q.tx = tx
	s, e := q.commandBatches(id)
	if e != nil {
		return 0, e
	}
	if len(s.batches) == 0 {
		return 0, errors.New("命令缺少批次计划")
	}
	for i, b := range s.batches {
		r := s.rows[i]
		switch r["status"] {
		case "PASSED":
			if b.First-1+b.Size > offset {
				return 0, errors.New("不能重新放行已完成的命令批次")
			}
		case "RUNNING":
			c := s.counts(b)
			state, reason := c.verdict(b, s.stop)
			if b.First-1+b.Size != offset || c.active != 0 || state == "RUNNING" {
				return 0, errors.New("上一批命令尚未完成")
			}
			// The normal task settlement cancels the rest of this batch and
			// freezes its final totals together with all unopened windows.
			if c.pending > 0 {
				return 0, nil
			}
			if e = q.decideBatch(id, b, c, state, reason); e != nil || state != "PASSED" {
				return 0, e
			}
		case "PENDING":
			if b.First-1 != offset || s.counts(b).pending != b.Size {
				return 0, errors.New("命令批次目标已变化")
			}
			result, e := q.exec("update node_action_batches set status='RUNNING',started_at=? where task_id=? and sequence=? and status='PENDING'", now(), id, b.Number)
			if e != nil {
				return 0, e
			}
			if n, e := result.RowsAffected(); e != nil || n != 1 {
				return 0, errors.New("命令批次已被处理")
			}
			if e = q.audit("node.action.batch.opened", "task", id, object{"batch": b.Number, "first": b.First, "planned": b.Size, "canary": b.Canary}); e != nil {
				return 0, e
			}
			return b.Size, nil
		default:
			return 0, nil
		}
	}
	return 0, nil
}

func (a *API) SettleCommandBatches(ctx context.Context, tx *sql.Tx, id string, cancelled bool) error {
	q := a.recoveryRequest(ctx)
	q.tx = tx
	s, e := q.commandBatches(id)
	if e != nil {
		return e
	}
	for i, b := range s.batches {
		row := s.rows[i]
		if row["decidedAt"] != nil {
			continue
		}
		c := s.counts(b)
		state, reason := c.verdict(b, s.stop)
		switch {
		case state == "PAUSED":
		case cancelled:
			state, reason = "CANCELLED", "任务已取消"
		case row["status"] == "PENDING":
			state, reason = "CANCELLED", "未放行，前序批次未通过、权限变化或执行中断"
		case c.failed > 0 && s.stop:
			state, reason = "STOPPED", "遇到失败，按策略停止"
		}
		if e = q.decideBatch(id, b, c, state, reason); e != nil {
			return e
		}
	}
	return nil
}
