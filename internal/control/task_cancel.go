package control

import (
	"database/sql"
	"errors"

	"github.com/go-chi/chi/v5"
)

func (q *request) cancelTask() (any, error) {
	id := chi.URLParam(q.Request, "id")
	at := now()
	// Serialize with worker claims. Once claimed, the lease owner settles
	// remote receipts after observing CANCEL_REQUESTED on its heartbeat.
	var status string
	err := q.row(`update tasks set status=case when status='PENDING' then 'CANCELLED' else 'CANCEL_REQUESTED' end,
		cancel_requested_at=coalesce(cancel_requested_at,?),updated_at=?,
		finished_at=case when status='PENDING' then ? else finished_at end
		where id=? and deleted_at is null and status in ('PENDING','RUNNING','CANCEL_REQUESTED') returning status`, at, at, at, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		var exists bool
		if err := q.row("select exists(select 1 from tasks where id=? and deleted_at is null)", id).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return nil, reject(404, "任务不存在")
		}
		return nil, reject(400, "已结束的任务不能取消")
	}
	if err != nil {
		return nil, err
	}
	if status == "CANCELLED" {
		if _, err := q.exec("update task_targets set status='CANCELLED',finished_at=? where task_id=? and status='PENDING'", at, id); err != nil {
			return nil, err
		}
	}
	if err := q.audit("task.cancel", "task", id, object{}); err != nil {
		return nil, err
	}
	return q.taskDetail()
}
