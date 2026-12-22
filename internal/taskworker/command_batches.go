package taskworker

import (
	"context"
	"database/sql"
	"errors"
)

// A command keeps the ordinary SSH queue, target bindings and per-step guard.
// Only the next window of that immutable, ordered target list may be admitted.
type CommandBatches interface {
	AdvanceCommandBatch(context.Context, *sql.Tx, string, int) (int, error)
	SettleCommandBatches(context.Context, *sql.Tx, string, bool) error
}

var errBatchBlocked = errors.New("本批已停止接收新目标")

func (h *Host) dispatchBatches(ctx context.Context, j *Job, p Plan, targets []Binding) error {
	j.commandBatch = true
	j.stopOnFailure = p.FailurePolicy == "STOP"
	for offset := 0; ; {
		var size int
		err := h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
			if err := h.queue.checkDispatch(ctx, tx, j); err != nil {
				return err
			}
			var e error
			size, e = h.queue.CommandBatches.AdvanceCommandBatch(ctx, tx, j.ID, offset)
			return e
		})
		if err != nil || size == 0 {
			return err
		}
		end := offset + size
		if size < 1 || end > len(targets) {
			return errors.New("命令批次超出已核对的目标范围")
		}
		// dispatch removes admitted entries in place, so cap each slice.
		if err = h.dispatch(ctx, j, p, targets[offset:end:end]); err != nil {
			return err
		}
		offset = end
	}
}
