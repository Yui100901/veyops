package taskworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

var errImageDeferred = errors.New("image targets not all ready")

func groupedImage(j *Job) bool {
	var p struct {
		ImageOperation struct{ DestinationServerIDs []string }
	}
	return json.Unmarshal(j.Raw, &p) == nil && len(p.ImageOperation.DestinationServerIDs) > 0
}

func (h *Host) runImageTransfer(ctx context.Context, j *Job, p Plan, bindings []Binding) error {
	if h.ImageTransfer == nil || len(bindings) != len(p.Targets) {
		return errors.New("invalid image transfer targets")
	}
	if err := h.admitTogether(ctx, j, bindings); err != nil {
		return err
	}
	steps := map[string]string{}
	for _, b := range bindings {
		id, err := h.queue.beginStep(ctx, j, b, p.Steps[0], 0, nil)
		if err != nil {
			return err
		}
		steps[b.RowID] = id
	}
	verify := func(ctx context.Context) error {
		// An archive may take minutes to arrive. The original grant must
		// still cover the source and every destination at each write.
		return h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
			return h.queue.checkDispatch(ctx, tx, j)
		})
	}
	finish := func(b Binding, r Result) error {
		if err := h.queue.receipt(ctx, j, steps[b.RowID], true, r); err != nil {
			return err
		}
		return h.queue.receipt(ctx, j, b.RowID, false, r)
	}
	limited, cancel := context.WithTimeout(ctx, time.Duration(p.Timeout)*time.Second)
	defer cancel()
	return h.ImageTransfer(limited, j, bindings, verify, finish)
}

// Admit the whole set in one transaction so two opposing transfers cannot
// deadlock while each owns one host slot and waits for the other.
func (h *Host) admitTogether(ctx context.Context, j *Job, bindings []Binding) error {
	ordered := slices.Clone(bindings)
	slices.SortFunc(ordered, func(a, b Binding) int { return strings.Compare(a.Target.ID, b.Target.ID) })
	// No server slot may be held while waiting for the next server. This also
	// orders opposite-direction transfers against Nest's atomic admissions.
	err := h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
		if err := h.queue.checkDispatch(ctx, tx, j); err != nil {
			return err
		}
		for _, b := range ordered {
			ok, err := h.queue.admitTarget(ctx, tx, j, b)
			if err != nil {
				return err
			}
			if !ok {
				return errImageDeferred
			}
		}
		return nil
	})
	if errors.Is(err, errImageDeferred) {
		err = h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
			return one(tx.ExecContext(ctx, h.queue.sql("update tasks set status='PENDING',lease_owner=null,lease_expires_at=null,available_at=$1 where id=$2 and status='RUNNING'"), h.queue.now()+500, j.ID))
		})
		if err == nil {
			return errImageDeferred
		}
	}
	return err
}
