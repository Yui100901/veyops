package taskworker

import (
	"context"
	"database/sql"

	"github.com/google/uuid"
)

// Only the standalone owner claims these rows. A key prefix by itself is
// insufficient: the run, node, task, target and current admission must agree.
const linkedGraphTask = `tasks.task_type='GRAPH_MODULE' and tasks.origin='USER' and tasks.deleted_at is null
 and exists(select 1 from execution_node_runs n join execution_flow_runs r on r.id=n.run_id
 join task_targets x on x.task_id=n.task_id and x.server_id=r.execution_server_id
 where n.task_id=tasks.id and n.status='RUNNING' and n.dispatch_json is null
 and tasks.idempotency_key='execution-flow:'||n.id||':go-command-v1'
 and r.created_by=tasks.created_by and r.project_id=tasks.project_id and r.deleted_at is null
 and r.execution_admitted_at is not null and r.status in ('RUNNING','CANCEL_REQUESTED'))`

// GraphCommand is issued exclusively by the transactional graph runner.
type GraphCommand struct {
	RunID     string `json:"runId"`
	NodeRowID string `json:"nodeRowId"`
	Token     string `json:"token"`
	First     bool   `json:"first"`
	Cleanup   bool   `json:"cleanup"`
}

func (p Plan) graphSession(steps []Step) (*canvasSession, bool) {
	g := p.GraphCommand
	if g == nil || p.CanvasWorkspace == nil || g.First && g.Cleanup {
		return nil, false
	}
	if u, err := uuid.Parse(g.Token); err != nil || u.String() != g.Token {
		return nil, false
	}
	s, err := p.CanvasWorkspace.session(g.RunID, steps)
	if err != nil {
		return nil, false
	}
	s.marker = ".veyops-owner-" + g.Token
	s.retention = "ALWAYS_KEEP"
	if g.Cleanup {
		s.retention = "ALWAYS_CLEAN"
	}
	return s, g.First
}

// Recheck the linkage immediately before admitting, opening SSH, dispatching
// and logging. A cancellation or revoked principal cannot start a later step.
func (q *Queue) checkGraphCommand(ctx context.Context, tx *sql.Tx, j *Job) error {
	if !q.GraphCommands || j.graph == nil || j.graphServer == "" {
		return ErrLease
	}
	g := j.graph
	var ok bool
	err := tx.QueryRowContext(ctx, q.sql(`select exists(select 1 from execution_flow_runs r
 join execution_node_runs n on n.run_id=r.id join users u on u.id=r.created_by join projects p on p.id=r.project_id
 where r.id=$1 and n.id=$2 and n.task_id=$3 and r.execution_server_id=$4
 and n.status='RUNNING' and r.status='RUNNING' and r.execution_admitted_at is not null
 and r.deleted_at is null and p.deleted_at is null and u.status='ACTIVE' and u.role in ('ADMIN','OPERATOR') and u.must_change_password=0)`), g.RunID, g.NodeRowID, j.ID, j.graphServer).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrLease
	}
	return CheckGraphAutomation(ctx, tx, g.RunID)
}
