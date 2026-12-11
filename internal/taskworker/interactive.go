package taskworker

import (
	"context"
	"database/sql"
	"errors"
	"github.com/Yui100901/veyops/internal/secrets"
	"io"
	"sort"
	"strings"
	"time"
)

type interaction func(context.Context, func(string) error) error

// Consume under the task attempt lock before writing to the SSH channel. A
// broken connection after commit cannot replay sensitive input on reconnect.
func (h *Host) inputs(j *Job, b Binding) interaction {
	q := h.queue
	return func(ctx context.Context, write func(string) error) error {
		ticker := time.NewTicker(400 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
			var available bool
			if e := q.db.QueryRowContext(ctx, q.sql("select exists(select 1 from interactive_command_inputs where task_target_id=$1)"), b.RowID).Scan(&available); e != nil {
				return e
			}
			if !available {
				continue
			}
			var lines []string
			e := q.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
				var running bool
				e := tx.QueryRowContext(ctx, q.sql("select exists(select 1 from task_targets where id=$1 and task_id=$2 and status='RUNNING')"), b.RowID, j.ID).Scan(&running)
				if e != nil || !running {
					return ErrLease
				}
				rows, e := tx.QueryContext(ctx, q.sql("select encrypted_input from interactive_command_inputs where task_target_id=$1 and created_at>=$2 order by sequence limit 17"), b.RowID, q.now()-120_000)
				if e != nil {
					return e
				}
				for rows.Next() {
					var envelope string
					if e = rows.Scan(&envelope); e != nil {
						rows.Close()
						return e
					}
					lines = append(lines, envelope)
				}
				e = rows.Err()
				rows.Close()
				if e != nil {
					return e
				}
				if len(lines) > 16 {
					return errors.New("交互输入队列超过上限")
				}
				_, e = tx.ExecContext(ctx, q.sql("delete from interactive_command_inputs where task_target_id=$1"), b.RowID)
				return e
			})
			if e != nil {
				return e
			}
			for _, encrypted := range lines {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				// An established terminal may outlive its frozen host or credential.
				// Retire that session before forwarding any more input.
				if _, e := q.credential(ctx, b.Target, h.vault); e != nil {
					return e
				}
				line, e := h.vault.OpenBound(b.RowID, encrypted, 16384)
				if e != nil {
					return e
				}
				if !strings.HasSuffix(line, "\n") {
					return errors.New("无效交互输入")
				}
				if e = write(line); e != nil {
					return e
				}
			}
		}
	}
}

func submitLine(input io.Writer, streams []*redactor, line string) error {
	// Add all individual lines before the first byte can be echoed. Bound the
	// total pattern memory for long-lived terminals.
	parts := map[string]string{}
	for _, s := range strings.Split(strings.TrimSuffix(line, "\n"), "\n") {
		if s != "" {
			parts[s] = s
		}
	}
	extra := secrets.RedactionPatterns(parts)
	if len(streams) > 0 && len(extra) > 0 {
		// Both streams start with the same immutable list. Only this session's
		// input goroutine replaces it; output goroutines read it under their lock.
		current := streams[0].patterns
		known := make(map[string]bool, len(current))
		for _, pattern := range current {
			known[string(pattern)] = true
		}
		var additions [][]byte
		for _, pattern := range extra {
			if !known[string(pattern)] {
				additions = append(additions, pattern)
			}
		}
		if len(additions) > 0 {
			if len(current)+len(additions) > 1024 {
				return errors.New("交互输入保护容量已满")
			}
			patterns := append(append([][]byte{}, current...), additions...)
			sort.Slice(patterns, func(i, j int) bool { return len(patterns[i]) > len(patterns[j]) })
			for _, stream := range streams {
				stream.mu.Lock()
				stream.patterns = patterns
				stream.mu.Unlock()
			}
		}
	}
	_, e := io.WriteString(input, line)
	return e
}
