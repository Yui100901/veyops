package taskworker

import (
	"context"
	"database/sql"
	"github.com/Yui100901/veyops/internal/tasklog"
	"time"
)

// Frozen previews can be shared by a distribution and a later restore. Keep
// their encrypted content until every referencing job has finished.
func (q *Queue) cleanPreviews(ctx context.Context) error {
	tx, e := q.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = q.ownerOK(ctx, tx); e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, q.sql(`delete from config_file_previews where task_id is null and expires_at<=$1 and id in (select id from config_file_previews where task_id is null and expires_at<=$1 order by expires_at limit 100)`), q.now())
	if e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, q.sql(`update config_file_previews set encrypted_source=null where encrypted_source is not null and id in (
 select p.id from config_file_previews p join tasks t on t.id=p.task_id where p.encrypted_source is not null and t.finished_at<$1
 and not exists(select 1 from config_file_changes c join tasks r on r.id=c.task_id where c.preview_id=p.id and r.finished_at is null)
 order by t.finished_at limit 100)`), q.now()-(7*24*time.Hour).Milliseconds())
	if e != nil {
		return e
	}
	return tx.Commit()
}

// A config-file result and its audit entry commit before the target receipt.
// Durable helper receipts can settle that window without performing a new write.
func (q *Queue) recoverFileReceipts(ctx context.Context, tx *sql.Tx, id string) error {
	rows, e := tx.QueryContext(ctx, q.sql(`select x.id,c.result from task_targets x join config_file_changes c on c.task_id=x.task_id and c.server_id=x.server_id where x.task_id=$1 and x.status='RUNNING' and c.result is not null`), id)
	if e != nil {
		return e
	}
	type record struct{ id, result string }
	var records []record
	for rows.Next() {
		var r record
		if e = rows.Scan(&r.id, &r.result); e != nil {
			rows.Close()
			return e
		}
		records = append(records, r)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, r := range records {
		status := "FAILED"
		var code any
		switch r.result {
		case "APPLIED", "RESTORED":
			status = "SUCCESS"
			code = 0
		case "UNKNOWN":
			status = "NEEDS_ATTENTION"
		}
		for _, table := range []string{"task_steps", "task_targets"} {
			key := "task_target_id"
			if table == "task_targets" {
				key = "id"
			}
			_, e = tx.ExecContext(ctx, q.sql("update "+table+" set status=$1,exit_code=$2,finished_at=$3 where task_id=$4 and "+key+"=$5 and status='RUNNING'"), status, code, q.now(), id, r.id)
			if e != nil {
				return e
			}
		}
	}
	return nil
}

func (h *Host) cleanLogs(ctx context.Context) error {
	q := h.queue
	tx, e := q.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = q.ownerOK(ctx, tx); e != nil {
		return e
	}
	// Advance past malformed rows to allow the rest of the backlog to be collected.
	scope := ""
	if !h.CleanAllArchivedLogs {
		scope = "task_type in ('COMMAND','OPERATION_PLAN','CONFIG_FILE','IMAGE_OPERATION') and "
	}
	// Only explicit archival transfers ownership of files (including image
	// archives) to this collector. Never unlink another task's shared key.
	sel := q.sql("select id,log_file_key,created_at from tasks t where " + scope + `deleted_at is not null and lease_owner is null and status in ('SUCCESS','FAILED','PARTIAL_FAILED','TIMED_OUT','CANCELLED','NEEDS_ATTENTION')
 and log_file_key is not null and id>$1 and not exists(select 1 from system_settings s where s.key=$2||t.id)
 and not exists(select 1 from tasks x where x.id<>t.id and x.log_file_key=t.log_file_key)
 order by id limit 100`)
	if q.db.Dialect == "postgres" {
		sel += " for update skip locked"
	}
	rows, e := tx.QueryContext(ctx, sel, h.cleanupCursor, tasklog.RetentionOwner)
	if e != nil {
		return e
	}
	type file struct {
		id, key string
		created int64
	}
	var batch []file
	for rows.Next() {
		var f file
		if e = rows.Scan(&f.id, &f.key, &f.created); e != nil {
			rows.Close()
			return e
		}
		batch = append(batch, f)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, f := range batch {
		if e = tasklog.Remove(h.dir, f.id, f.key, f.created); e != nil {
			continue
		}
		if _, e = tx.ExecContext(ctx, q.sql("update tasks set log_file_key=null,log_size_bytes=0 where id=$1"), f.id); e != nil {
			return e
		}
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	h.cleanupCursor = ""
	if len(batch) == 100 {
		h.cleanupCursor = batch[99].id
	}
	return nil
}
