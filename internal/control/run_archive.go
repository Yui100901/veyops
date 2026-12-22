package control

import (
	"database/sql"
	"errors"
	"log"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/tasklog"
	"github.com/go-chi/chi/v5"
)

const archiveTerminal = "'SUCCESS','FAILED','PARTIAL_FAILED','CANCELLED','TIMED_OUT','NEEDS_ATTENTION'"

func (q *request) archiveTask() (any, error) {
	id := chi.URLParam(q.Request, "id")
	_, err := q.write(operator, false, func(q *request) (any, error) {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		var owner, key string
		var linked bool
		err := q.row(`select created_by,coalesce(idempotency_key,''), exists(select 1 from execution_node_runs where task_id=t.id union all select 1 from execution_flow_runs where task_id=t.id)
			from tasks t where t.id=? and t.deleted_at is null`, id).Scan(&owner, &key, &linked)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(404, "任务不存在")
		}
		if err != nil {
			return nil, err
		}
		if owner != q.user.ID && q.user.Role != "ADMIN" {
			return nil, reject(403, "仅执行者和管理员可以删除任务")
		}
		if linked || strings.HasPrefix(key, "execution-flow:") {
			return nil, reject(409, "请在所属执行流中删除该运行记录")
		}
		if err = q.markArchivedTask(id, now(), false); err != nil {
			return nil, err
		}
		return nil, q.audit("task.delete", "task", id, object{})
	})
	if err != nil {
		return nil, err
	}
	q.cleanArchivedLog(id)
	return object{"id": id}, nil
}

func (q *request) markArchivedTask(id string, at int64, related bool) error {
	query := "update tasks set deleted_at=?,updated_at=? where id=? and lease_owner is null and not (task_type='NODE_ACTION' and status='NEEDS_ATTENTION') and status in (" + archiveTerminal + ")"
	if !related {
		query += " and deleted_at is null"
	}
	result, err := q.exec(query, at, at, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return reject(409, "关联任务仍在处理或已变化，请刷新后重试")
	}
	return err
}

// The tombstone commits before touching files. Leave the key available for retry on I/O failure.
func (q *request) cleanArchivedLog(id string) {
	_, err := q.jobTransaction(func() (any, error) {
		var key string
		var created int64
		query := "select log_file_key,created_at from tasks t where id=? and deleted_at is not null and lease_owner is null and log_file_key is not null and not exists(select 1 from tasks x where x.id<>t.id and x.log_file_key=t.log_file_key)"
		if q.api.Database.Dialect == "postgres" {
			query += " for update"
		}
		err := q.row(query, id).Scan(&key, &created)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if err = tasklog.Remove(taskLogDir(), id, key, created); err != nil {
			return nil, err
		}
		_, err = q.exec("update tasks set log_file_key=null,log_size_bytes=0 where id=?", id)
		return nil, err
	})
	if err != nil {
		log.Printf("task log cleanup deferred for %q", id)
	}
}

func (q *request) archiveGraphRun() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	run, err := resourceParam(q, "run")
	if err != nil {
		return nil, err
	}
	var taskIDs []string
	_, err = q.write(operator, false, func(q *request) (any, error) {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		var owner string
		var parent sql.NullString
		err := q.row("select created_by,parent_run_id from execution_flow_runs where project_id=? and id=? and deleted_at is null", project, run).Scan(&owner, &parent)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(404, "执行记录不存在")
		}
		if err != nil {
			return nil, err
		}
		if owner != q.user.ID && q.user.Role != "ADMIN" {
			return nil, reject(403, "仅执行者和管理员可以删除运行记录")
		}
		if parent.Valid {
			return nil, reject(409, "请在主执行流中删除子执行流记录")
		}
		const tree = `with recursive tree(id) as (select id from execution_flow_runs where id=? union select r.id from execution_flow_runs r join tree on tree.id=r.parent_run_id) `
		query := tree + "select r.id,r.status,r.project_id,r.task_id,r.workspace_path,r.workspace_cleaned_at from execution_flow_runs r join tree on tree.id=r.id order by r.id"
		if q.api.Database.Dialect == "postgres" {
			query += " for update of r"
		}
		runs, err := q.rows(query, run)
		if err != nil {
			return nil, err
		}
		runIDs := make([]string, 0, len(runs))
		tasks := map[string]bool{}
		for _, r := range runs {
			if r["project_id"] != project || (!terminalTask(field(r, "status")) && r["status"] != "SKIPPED") {
				return nil, reject(409, "执行流结束后才可以删除")
			}
			if r["status"] == "NEEDS_ATTENTION" || r["workspace_path"] != nil && r["workspace_cleaned_at"] == nil {
				return nil, reject(409, "请先核实远端结果并按工作区策略清理")
			}
			runIDs = append(runIDs, field(r, "id"))
			tasks[field(r, "task_id")] = true
		}
		selected := " in (" + q.listParam() + ")"
		ids := encode(runIDs)
		nodes, err := q.rows("select task_id,evidence_json from execution_node_runs where run_id"+selected, ids)
		if err != nil {
			return nil, err
		}
		for _, n := range nodes {
			evidence, err := parseObject(n["evidence_json"])
			if err != nil {
				return nil, err
			}
			tasks[field(n, "task_id")] = true
			tasks[field(evidence, "snapshotTaskId")] = true
		}
		delete(tasks, "")
		for id := range tasks {
			taskIDs = append(taskIDs, id)
		}
		slices.Sort(taskIDs)
		stamp := now()
		group := &historyRetentionGroup{}
		byRun := map[string]*historyRetentionGroup{}
		for _, id := range runIDs {
			byRun[id] = group
		}
		if err = q.retentionReferences(byRun, stamp); err != nil {
			return nil, err
		}
		if group.Protected != "" || group.HistoryReason != "" {
			return nil, reject(409, "该记录仍有审计、产物、通知或发布引用，暂不可删除")
		}
		if err = q.tombstoneRuns(runIDs, taskIDs, stamp); err != nil {
			return nil, err
		}
		return nil, q.audit("execution-flow.delete", "flow-run", run, object{"projectId": project})
	})
	if err != nil {
		return nil, err
	}
	for _, id := range taskIDs {
		q.cleanArchivedLog(id)
	}
	return object{"id": run}, nil
}
