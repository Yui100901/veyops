package graphadvance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// CheckHandoff inspects the frozen snapshots through the same decoder as
// restart. Do not lock, admit a host, advance a node or run any remote code.
func (r *Runner) CheckHandoff(ctx context.Context) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	last := ""
	for {
		rows, err := tx.QueryContext(ctx, `select id from execution_flow_runs where deleted_at is null and status in (`+active+`) and id>$1 order by id limit 64`, last)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			if err := rows.Scan(&last); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, last)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, id := range ids {
			run, err := r.loadSnapshot(ctx, tx, id, "", false)
			if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrUnsupported) || err == nil && run.host.Valid && !run.admitted.Valid && run.status != "QUEUED" && run.status != "CANCEL_REQUESTED" {
				return fmt.Errorf("独立模式无法继续执行流 %.48q，请在旧执行端核查后重新检查", id)
			}
			if err != nil {
				return err
			}
		}
		if len(ids) < 64 {
			return nil
		}
	}
}
