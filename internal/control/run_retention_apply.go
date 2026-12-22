package control

import (
	"database/sql"
	"errors"

	"github.com/Yui100901/veyops/internal/tasklog"
)

// Manual and policy-based removal use the same tombstones. Keep the rows,
// task receipts, provenance, deployment ledger and audit relationships intact.
func (q *request) tombstoneRuns(runs, tasks []string, stamp int64) error {
	selected := " in (" + q.listParam() + ")"
	ids := encode(runs)
	for _, id := range tasks {
		if err := q.markArchivedTask(id, stamp, true); err != nil {
			return err
		}
	}
	if _, err := q.exec("update execution_node_runs set log='' where run_id"+selected, ids); err != nil {
		return err
	}
	res, err := q.exec("update execution_flow_runs set deleted_at=? where id"+selected+" and status in ("+archiveTerminal+",'SKIPPED')", stamp, ids)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != int64(len(runs)) {
		return reject(409, "运行状态已变化，请重新预览")
	}
	return err
}

func (q *request) applyRetention(plan retentionPlan, stamp int64, after string) (object, error) {
	deleted, cleaned, deferred, visited := 0, 0, 0, 0
	cursor := ""
	for _, g := range plan.Candidates {
		if g.Key <= after {
			continue
		}
		if visited == retentionBatch {
			break
		}
		visited++
		cursor = g.Key
		if len(g.Runs) > 0 {
			if err := q.tombstoneRuns(g.Runs, g.Tasks, stamp); err != nil {
				return nil, err
			}
			for _, task := range g.Tasks {
				if err := q.storeResourceRecord(tasklog.RetentionOwner+task, object{"retiredAt": stamp}); err != nil {
					return nil, err
				}
			}
			if err := q.audit("execution-flow.retire", "flow-run", g.Runs[0], object{"projectId": g.Project, "runs": g.Runs}); err != nil {
				return nil, err
			}
			deleted += len(g.Runs)
		}
		for _, log := range g.Logs {
			ok, err := q.retireTaskLog(log, stamp)
			if err != nil {
				return nil, err
			}
			if ok {
				cleaned++
			} else {
				deferred++
			}
		}
	}
	if visited < retentionBatch {
		cursor = ""
	}
	out := object{"history": deleted, "logs": cleaned, "deferred": deferred, "cursor": cursor, "remaining": max(0, len(plan.Candidates)-visited)}
	if visited == 0 {
		return out, nil
	}
	return out, q.audit("run-retention.execute", "system", runRetentionKey, out)
}

// Acquire the individual task lock before opening the log. Keep the original
// key for image downloads. A failed remove or a crash before the marker
// commits leaves the same candidate eligible for an idempotent retry.
func (q *request) retireTaskLog(l retentionLog, stamp int64) (bool, error) {
	query := `select id from tasks t where t.id=? and log_file_key=? and created_at=? and lease_owner is null
 and status in (` + archiveTerminal + `) and not exists(select 1 from tasks x where x.id<>t.id and x.log_file_key=t.log_file_key)
 and not exists(select 1 from system_settings where key=?)`
	if q.api.Database.Dialect == "postgres" {
		query += " for update of t"
	}
	var id string
	err := q.row(query, l.ID, l.Key, l.Created, prunedTaskLog+l.ID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, reject(409, "日志关联已变化，请重新预览")
	}
	if err != nil {
		return false, err
	}
	if err = tasklog.RemoveLogs(taskLogDir(), id, l.Key, l.Created); err != nil {
		return false, q.audit("task.log.retire.deferred", "task", id, object{"reason": "日志文件归属或读写权限待核查"})
	}
	if err = q.storeResourceRecord(prunedTaskLog+id, object{"cleanedAt": stamp, "bytes": l.Size}); err != nil {
		return false, err
	}
	if _, err = q.exec("update tasks set log_size_bytes=0 where id=?", id); err != nil {
		return false, err
	}
	return true, q.audit("task.log.retire", "task", id, object{"bytes": l.Size})
}
