package runledger

import (
	"context"
)

// Children preserves legacy same-project cancellation. A foreign row with a
// parent pointer alone conveys no rights. Cross-project calls also require
// the atomic operation receipt and both ends of the caller link.
const Children = `select c.id,c.project_id from execution_flow_runs c where c.parent_run_id=$1 and c.deleted_at is null
 and (c.project_id=$2 or exists(
 select 1 from project_operation_calls a join execution_node_runs n on n.id=a.node_run_id and n.run_id=a.parent_run_id
 join execution_flow_runs p on p.id=n.run_id
 where a.run_id=c.id and a.parent_run_id=$1 and a.caller_project_id=$2 and p.project_id=$2 and n.node_type='FLOW_CALL'
 and n.child_run_id=c.id and c.created_by=a.actor_id and p.created_by=a.actor_id and a.source='FLOW_CALL' and a.project_id=c.project_id and a.graph_version=c.version and a.flow_id=c.flow_id))
 order by c.id`

// A revision change invalidates unstarted work. A runner must still observe
// the terminal result of any task that crossed the dispatch boundary.
func OperationLive(ctx context.Context, tx Reader, run string) (bool, error) {
	var live bool
	e := tx.QueryRowContext(ctx, `select not exists(select 1 from project_operation_calls c
 join project_operations o on c.operation_id=o.id
 join users u on u.id=c.actor_id join projects p on p.id=c.project_id
 where c.run_id=$1 and (c.revision<>o.revision or o.enabled<>1 or p.deleted_at is not null
 or exists(select 1 from system_settings scope where scope.key='access:user:'||c.actor_id)
 or u.status<>'ACTIVE' or u.role not in ('ADMIN','OPERATOR') or u.must_change_password<>0))`, run).Scan(&live)
	return live, e
}
