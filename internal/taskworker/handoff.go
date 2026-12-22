package taskworker

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// The automatic check rejects due pending work excluded by the worker's
// actual claim filter. The explicit offline check also covers future and
// approval-held work, missing targets and non-recoverable attempts. FIFO,
// temporary capacity and the availability date are not migration failures.
func (q *Queue) CheckHandoff(ctx context.Context, offline bool) error {
	var args []any
	scope := "status='PENDING' and available_at<=" + q.sql("$1")
	compatible := q.eligible()
	if offline {
		scope = "status in ('PENDING','RUNNING','CANCEL_REQUESTED')"
		device := "false"
		if q.NodeActions != nil {
			device = "(" + q.nodeTask() + " and exists(select 1 from node_action_targets d where d.task_id=tasks.id and d.status='PENDING'))"
		}
		compatible = "(" + compatible + ") and (case when status='PENDING' then (" + q.localRebuild() + ") or " + device + " or exists(select 1 from task_targets x where x.task_id=tasks.id and x.status='PENDING' and x.server_id is not null) else lease_owner like 'go-worker/%' and lease_expires_at is not null end)"
	} else {
		args = append(args, q.now())
	}
	if q.Plan.InDrain() {
		// Only a persisted drain can take over running work excluded by the
		// normal claim filter. Unrelated or unsent rows still fail handoff.
		scope += " and not (status in ('RUNNING','CANCEL_REQUESTED') and lease_owner like 'go-worker/%' and exists(select 1 from module_drain_work d join module_changes c on c.revision=d.revision where d.work_id=tasks.id and d.kind='TASK' and c.phase='DRAINING' and c.revision=" + fmt.Sprint(q.Plan.Revision()) + "))"
	}
	query := `select id,task_type,status,count(*) over() from tasks where ` + scope + ` and not coalesce((` + compatible + `),false) order by created_at,id limit 5`
	rows, err := q.db.QueryContext(ctx, query, args...)
	if err != nil {
		return errors.New("无法检查任务交接，请核对数据库迁移和任务快照格式")
	}
	defer rows.Close()
	var count int64
	var sample []string
	for rows.Next() {
		var id, kind, status string
		if err := rows.Scan(&id, &kind, &status, &count); err != nil {
			return err
		}
		sample = append(sample, fmt.Sprintf("%.48q %.32q %.20q", id, kind, status))
	}
	if err := rows.Err(); err != nil {
		return errors.New("无法读取待交接任务，请核对数据库迁移和任务快照格式")
	}
	if count > 0 {
		return fmt.Errorf("存在 %d 个独立模式无法领取或回收的任务，请在旧执行端排空或核查后重新检查。任务 ID、类型和状态（最多 5 个）为 %s", count, strings.Join(sample, "，"))
	}
	return nil
}
