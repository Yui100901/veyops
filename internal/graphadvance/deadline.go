package graphadvance

import (
	"context"
	"database/sql"
)

func (run *execution) deadline() int64 {
	if !run.admitted.Valid || run.limit == 0 {
		return run.operationDeadline
	}
	until := run.admitted.Int64 + run.limit*1000
	if run.operationDeadline > 0 {
		return min(until, run.operationDeadline)
	}
	return until
}

// A timeout goes through the same task cancellation and lease reconciliation
// as an operator stop. Record the cause under the run lock so a restart or a
// later expiry during a manual stop cannot turn cancellation into a timeout.
func (run *execution) enforceDeadline(ctx context.Context, tx *sql.Tx, now int64) error {
	until := run.deadline()
	if until == 0 || now < until {
		return nil
	}
	if run.status == "CANCEL_REQUESTED" {
		return tx.QueryRowContext(ctx, `select exists(select 1 from audit_logs where action='execution-flow.timeout' and resource_type='flow-run' and resource_id=$1)`, run.id).Scan(&run.timedOut)
	}
	locations := []string{}
	for _, key := range run.route.Order {
		n := run.nodes[key]
		if !terminal(n.status) && (n.task.Valid || n.status == "WAITING" || n.waitingForTarget || run.join(n).State == "ready") {
			locations = append(locations, n.key)
		}
	}
	if err := run.audit(ctx, tx, now, "", "execution-flow.timeout", object{"timeoutSeconds": run.limit, "expiresAt": until, "nodeIds": locations}); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, "update execution_flow_runs set status='CANCEL_REQUESTED' where id=$1 and status=$2 returning status", run.id, run.status).Scan(&run.status); err != nil {
		return err
	}
	run.timedOut = true
	return nil
}

// Only clean an initialized, quiescent workspace. In particular, closing an
// SSH session never proves the remote process has stopped. The cleanup task
// can only run the marker-checked removal and cannot capture an artifact.
func (run *execution) interruptedWorkspace(ctx context.Context, tx *sql.Tx, end *nodeRun, now int64) error {
	initialized, unknown := false, false
	for _, n := range run.nodes {
		if end == n {
			continue
		}
		if !terminal(n.status) {
			return nil
		}
		if !n.task.Valid || n.kind == "RESOURCE_ACTION" {
			continue
		}
		switch n.status {
		case "SUCCESS":
			initialized = true
		case "CANCELLED", "TIMED_OUT", "NEEDS_ATTENTION":
			unknown = true
		}
	}
	if initialized && !unknown && run.route.commands.Workspace.Retention == "ALWAYS_CLEAN" {
		return run.enqueueCommand(ctx, tx, end, now, true)
	}
	reason := "执行已中断，按保留策略保留工作区。"
	if unknown || !initialized {
		reason = "无法确认远端已停止或工作区已初始化，保留现场并等待核查。"
	}
	return end.write(ctx, tx, "SKIPPED", reason, nil, end.started, millis(now), nil)
}
