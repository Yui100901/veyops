package taskworker

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"time"

	"github.com/Yui100901/veyops/internal/tasklog"
)

// A stage is a short transaction fenced by the current task attempt. No
// remote I/O is performed inside a stage or the terminal receipt transaction.
type ProtectionStage func(context.Context, string, func(*sql.Tx) error) error
type ProtectionCommit func(context.Context, *sql.Tx) error
type ProtectionExecutor func(context.Context, *Job, []Binding, ProtectionStage) (ProtectionCommit, Result)

func (h *Host) runProtection(ctx context.Context, j *Job, p Plan, parseErr error) error {
	if h.ServiceProtection == nil || parseErr != nil || p.Timeout != 3600 || p.Strategy != "PARALLEL" ||
		p.MaxParallel != len(p.Targets) || len(p.Steps) > 0 || p.Interactive || p.OperationChain != nil {
		return errors.New("数据保护任务快照无效")
	}
	bindings, err := h.queue.members(ctx, j, p)
	if err != nil {
		return err
	}
	if err := h.admitTogether(ctx, j, bindings); err != nil {
		return err
	}
	fence := func(ctx context.Context, stage string, fn func(*sql.Tx) error) error {
		return h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
			if err := fn(tx); err != nil || stage == "" {
				return err
			}
			if path.Base(j.LogKey) != j.ID+".log" {
				return errors.New("invalid task log identity")
			}
			size, err := tasklog.Append(h.dir, j.LogKey, "", []byte(stage+"\n"))
			if err != nil {
				return err
			}
			return one(tx.ExecContext(ctx, h.queue.sql("update tasks set log_size_bytes=$1 where id=$2"), size, j.ID))
		})
	}
	work, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	commit, result := h.ServiceProtection(work, j, bindings, fence)
	if commit == nil || work.Err() != nil {
		return ErrLease
	}
	finish, stop := context.WithTimeout(context.Background(), 8*time.Second)
	defer stop()
	return h.queue.change(finish, j, false, func(tx *sql.Tx, _ string) error {
		if err := commit(finish, tx); err != nil {
			return err
		}
		for _, b := range bindings {
			if err := h.queue.writeReceipt(finish, tx, j, b.RowID, false, result); err != nil {
				return err
			}
		}
		return h.queue.settle(finish, tx, j.ID, result.Status, false)
	})
}
