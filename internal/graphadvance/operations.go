package graphadvance

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Yui100901/veyops/internal/runledger"
)

// Validate the receipt in both directions. Legacy calls continue to require
// a single project, graph and version; only v2 may use an operation link.
func operationLink(ctx context.Context, tx *sql.Tx, parent, step, child, op string, rev int64) error {
	var ok bool
	e := tx.QueryRowContext(ctx, `select exists(select 1 from project_operation_calls a
 join execution_flow_runs r on r.id=a.run_id and r.project_id=a.project_id and r.version=a.graph_version and r.flow_id=a.flow_id
 join execution_flow_runs p on p.id=a.parent_run_id and p.project_id=a.caller_project_id
 join execution_node_runs n on n.id=a.node_run_id and n.run_id=p.id and n.child_run_id=r.id
 where a.run_id=$1 and p.id=$2 and n.id=$3 and a.operation_id=$4 and a.revision=$5
 and a.actor_id=p.created_by and a.actor_id=r.created_by and r.parent_run_id=p.id and p.id<>r.id
 and a.source='FLOW_CALL' and r.trigger_type='FLOW_CALL' and n.node_type='FLOW_CALL'
 and r.deleted_at is null and p.deleted_at is null and p.status in (`+active+`) and (r.status not in (`+active+`) or n.status='WAITING'))`, child, parent, step, op, rev).Scan(&ok)
	if e == nil && !ok {
		return ErrUnsupported
	}
	return e
}
func (run *execution) loadOperation(ctx context.Context, tx *sql.Tx, m object) error {
	key, version := text(m["operationId"]), seconds(m["revision"], 2147483647)
	var expiry int64
	err := tx.QueryRowContext(ctx, `select deadline_at from project_operation_calls where run_id=$1 and operation_id=$2 and revision=$3
 and project_id=$4 and actor_id=$5 and flow_id=$6 and graph_version=$7 and source=$8`,
		run.id, key, version, run.project, run.owner, run.flow, run.version, text(m["source"])).Scan(&expiry)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (expiry != seconds(m["deadlineAt"], 1<<53-1) || expiry <= 0) {
		return ErrUnsupported
	}
	if err != nil {
		return err
	}
	run.operationDeadline = expiry
	if run.parent.Valid {
		if m["parentRunId"] != run.parent.String || m["source"] != "FLOW_CALL" {
			return ErrUnsupported
		}
		if e := operationLink(ctx, tx, run.parent.String, text(m["nodeRunId"]), run.id, key, version); e != nil {
			return e
		}
	} else if m["source"] != "MANUAL" {
		return ErrUnsupported
	}
	return nil
}

func (run *execution) checkOperation(ctx context.Context, tx *sql.Tx, now int64) error {
	if run.operationDeadline == 0 || run.status == "CANCEL_REQUESTED" {
		return nil
	}
	if now >= run.operationDeadline {
		return run.enforceDeadline(ctx, tx, now)
	}
	live, e := runledger.OperationLive(ctx, tx, run.id)
	if e != nil || live {
		return e
	}
	if e = run.audit(ctx, tx, now, "", "execution-flow.operation-revoked", object{}); e != nil {
		return e
	}
	return tx.QueryRowContext(ctx, "update execution_flow_runs set status='CANCEL_REQUESTED' where id=$1 and status=$2 returning status", run.id, run.status).Scan(&run.status)
}
