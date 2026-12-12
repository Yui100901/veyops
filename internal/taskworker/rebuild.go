package taskworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// PublishRebuild records the verified image and its provenance inside the same
// transaction as the terminal task receipt. Engine calls never run inside it.
type PublishRebuild func(context.Context, *sql.Tx) (map[string]string, error)
type RebuildImage func(context.Context, *Job, func(context.Context) error) (PublishRebuild, Result)

func (h *Host) runRebuild(ctx context.Context, j *Job) error {
	var p Plan
	if h.ImageRebuild == nil || json.Unmarshal(j.Raw, &p) != nil || p.Timeout != 1200 || len(p.Targets) > 1 || len(p.Steps) > 0 || p.Interactive || p.OperationChain != nil {
		return errors.New("重建任务快照无效")
	}
	var target string
	if len(p.Targets) > 0 {
		pending, err := h.queue.members(ctx, j, p)
		if err != nil {
			return err
		}
		b := pending[0]
		for {
			admitted, err := h.queue.admit(ctx, j, b)
			if err != nil {
				return err
			}
			if admitted {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
		}
		target = b.RowID
	}
	guard := func(ctx context.Context) error {
		return h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
			var count int
			if err := tx.QueryRowContext(ctx, h.queue.sql("select count(*) from task_targets where task_id=$1"), j.ID).Scan(&count); err != nil {
				return err
			}
			if count != len(p.Targets) {
				return errors.New("重建目标已变化")
			}
			return nil
		})
	}
	if err := guard(ctx); err != nil {
		return err
	}
	work, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	publish, result := h.ImageRebuild(work, j, guard)
	finish, stop := context.WithTimeout(context.Background(), 8*time.Second)
	defer stop()
	return h.queue.change(finish, j, true, func(tx *sql.Tx, status string) error {
		var data map[string]string
		if result.Status == "SUCCESS" {
			if status != "RUNNING" || work.Err() != nil || publish == nil {
				return errors.New("重建任务已停止")
			}
			var err error
			if data, err = publish(finish, tx); err != nil {
				return err
			}
			result = success()
			result.ImageOperation = data
		} else if status == "CANCEL_REQUESTED" && result.Status == "FAILED" {
			result.Status = "CANCELLED"
		}
		if target != "" {
			if err := h.queue.writeReceipt(finish, tx, j, target, false, result); err != nil {
				return err
			}
		}
		if err := h.queue.settle(finish, tx, j.ID, result.Status, status == "CANCEL_REQUESTED"); err != nil {
			return err
		}
		raw, err := json.Marshal(map[string]any{"imageRebuild": data, "message": result.Message})
		if err != nil {
			return err
		}
		return one(tx.ExecContext(finish, h.queue.sql("update tasks set result_json=$1,error_summary=coalesce(nullif($2,''),error_summary) where id=$3"), string(raw), result.Message, j.ID))
	})
}
