// Package serverqueue defines the shared FIFO across graph runs and remote task targets.
package serverqueue

const queuedOperations = `'DOCKER_FLEET','APP_TRANSFER','COMMAND','OPERATION_PLAN','IMAGE_OPERATION','IMAGE_REBUILD','CONFIG_FILE','SERVICE_PROTECTION','PIPELINE','GRAPH_MODULE'`

// Only a node actually dispatched by a flow on this host inherits its slot.
const needsSlot = `not exists (
  with recursive lineage(id,parent_id) as (
    select r.id,r.parent_run_id from execution_node_runs n
    join execution_flow_runs r on r.id=n.run_id where n.task_id=p.id
    union all select r.id,r.parent_run_id from lineage join execution_flow_runs r on r.id=lineage.parent_id
  )
  select 1 from lineage join execution_flow_runs owner on owner.id=lineage.id
  where owner.execution_server_id=x.server_id and owner.execution_admitted_at is not null
    and owner.status in ('QUEUED','RUNNING','WAITING','CANCEL_REQUESTED')
)`

// These unions mirror server-execution-queue.ts. Both runtimes lock the same
// servers row when admitting a host; an admitted flow occupies one slot.
const Waiting = `select f.id,f.execution_server_id as server_id,f.created_at as queued_at from execution_flow_runs f where f.execution_server_id is not null and f.status='QUEUED' and f.execution_admitted_at is null
 and not exists(select 1 from system_settings hold where hold.key='entry-wait:'||f.id)
union all select x.id,x.server_id,coalesce(x.execution_queued_at,p.created_at) from task_targets x join tasks p on p.id=x.task_id where x.server_id is not null and x.status='PENDING' and p.status in ('RUNNING','PENDING') and p.task_type in (` + queuedOperations + `) and ` + needsSlot + ` and p.available_at<=$1`
const Occupying = `select execution_server_id as server_id from execution_flow_runs where execution_admitted_at is not null and status in ('QUEUED','RUNNING','WAITING','CANCEL_REQUESTED')
union all select x.server_id from task_targets x join tasks p on p.id=x.task_id where p.task_type in (` + queuedOperations + `) and ` + needsSlot + ` and x.status='RUNNING' and p.status in ('RUNNING','CANCEL_REQUESTED')`
