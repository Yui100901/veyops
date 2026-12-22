package graphadvance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"sync"
	"time"

	"github.com/Yui100901/veyops/internal/flowsteps"
	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/Yui100901/veyops/internal/serverqueue"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
)

const active = "'QUEUED','WAITING','RUNNING','CANCEL_REQUESTED'"

type Runner struct {
	Resource  ResourceHandler
	HasModule func(string) bool
	Wake      func()
	db        *store.Store
	// Guard fences the transaction with the embedded worker's current lease.
	Guard    func(context.Context, *sql.Tx) error
	now      func() int64
	mu       sync.Mutex
	lastID   string
	lastTime int64
}

func New(db *store.Store) *Runner {
	return &Runner{db: db, now: func() int64 { return time.Now().UnixMilli() }}
}

// Tick visits one bounded page, including after restarts. A sleeping or
// unsupported run at the front must never starve subsequent runs.
func (r *Runner) Tick(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	const limit = 50
	rows, err := r.db.QueryContext(ctx, `select id,created_at from execution_flow_runs
  where deleted_at is null and status in (`+active+`)
  and (created_at,id)>($1,$2) order by created_at,id limit 50`, r.lastTime, r.lastID)
	if err != nil {
		return err
	}
	var batch []string
	var lastTime int64
	for rows.Next() {
		var id string
		if err = rows.Scan(&id, &lastTime); err != nil {
			rows.Close()
			return err
		}
		batch = append(batch, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	r.lastID, r.lastTime = "", 0
	if len(batch) == limit {
		r.lastID, r.lastTime = batch[len(batch)-1], lastTime
	}
	var first error
	for _, id := range batch {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err = r.Advance(ctx, id); err != nil && !errors.Is(err, ErrUnsupported) && first == nil {
			first = err
		}
	}
	return first
}

// Advance uses a separate transaction per run. Never hold the child lock
// while acquiring its parent's lock: a cancellation locks in the other order.
func (r *Runner) Advance(ctx context.Context, id string) error {
	seen := map[string]bool{}
	for id != "" {
		if seen[id] {
			return ErrUnsupported
		}
		seen[id] = true
		parent, err := r.advance(ctx, id)
		if err != nil {
			return err
		}
		id = parent
	}
	return nil
}

func (r *Runner) begin(ctx context.Context) (*sql.Tx, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if r.Guard != nil {
		if err = r.Guard(ctx, tx); err != nil {
			tx.Rollback()
			return nil, err
		}
	}
	return tx, nil
}

func (r *Runner) advance(ctx context.Context, id string) (string, error) {
	tx, err := r.begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	// Enqueue locks the server before the run. Use that same ordering for
	// admission so a concurrent duplicate submit cannot deadlock this pass.
	var host string
	err = tx.QueryRowContext(ctx, `select execution_server_id from execution_flow_runs
  where id=$1 and deleted_at is null and status='QUEUED' and execution_admitted_at is null
  and execution_server_id is not null`, id).Scan(&host)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if host != "" {
		var locked string
		if err = tx.QueryRowContext(ctx, "update servers set id=id where id=$1 returning id", host).Scan(&locked); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", ErrUnsupported
			}
			return "", err
		}
	}
	run, err := r.load(ctx, tx, id, "")
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !run.active() {
		return "", nil
	}
	now := r.now()
	if run.status == "CANCEL_REQUESTED" && r.HasModule != nil {
		if err = tx.QueryRowContext(ctx, "select exists(select 1 from module_drain_work w join module_changes c on c.revision=w.revision where w.kind='RUN' and w.work_id=$1 and c.phase='DRAINING')", id).Scan(&run.moduleStop); err != nil {
			return "", err
		}
	}
	if err = run.checkOperation(ctx, tx, now); err != nil {
		return "", err
	}
	if (run.platform || run.host.Valid) && !run.admitted.Valid && run.status != "CANCEL_REQUESTED" {
		if run.status != "QUEUED" || host != run.host.String {
			return "", ErrUnsupported
		}
		if run.schedule != nil {
			ok, err := run.schedule.Ready(ctx, tx, id)
			if err != nil || !ok {
				return "", err
			}
		}
		var ok bool
		if run.platform {
			var changed sql.Result
			changed, err = tx.ExecContext(ctx, "update execution_flow_runs set execution_admitted_at=$1 where id=$2 and execution_server_id is null and status='QUEUED' and execution_admitted_at is null", now, id)
			if err == nil {
				var count int64
				count, err = changed.RowsAffected()
				ok = count == 1
			}
		} else {
			ok, err = admit(ctx, tx, host, id, now)
		}
		if err != nil {
			return "", err
		}
		if !ok {
			if run.schedule != nil {
				return "", tx.Commit()
			}
			return "", nil
		}
		run.admitted = millis(now)
	}
	if err = run.settle(ctx, tx, now); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	if run.dispatched && r.Wake != nil {
		r.Wake()
	}
	if !run.active() {
		return run.parent.String, nil
	}
	return "", nil
}

func admit(ctx context.Context, tx *sql.Tx, host, id string, now int64) (bool, error) {
	var settings struct {
		Limit int `json:"maxConcurrentFlowsPerServer"`
	}
	var raw string
	err := tx.QueryRowContext(ctx, "select value_json from system_settings where key='system:execution-defaults'").Scan(&raw)
	if err == nil {
		if err = json.Unmarshal([]byte(raw), &settings); err != nil {
			return false, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if settings.Limit < 1 || settings.Limit > 10 {
		settings.Limit = 10
	}
	// Both queues share the same host lock, FIFO and in-use slot count.
	result, err := tx.ExecContext(ctx, `update execution_flow_runs set execution_admitted_at=$1
  where id=$2 and execution_server_id=$3 and status='QUEUED' and execution_admitted_at is null
   and id=(select id from (`+serverqueue.Waiting+`) w where server_id=$3 order by queued_at,id limit 1)
   and (select count(*) from (`+serverqueue.Occupying+`) a where server_id=$3)<$4`, now, id, host, settings.Limit)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// DrainCancelled reconciles a previously stopped run only. A disabled step
// provider is never asked to start work or clean a remote workspace.
func (r *Runner) DrainCancelled(ctx context.Context, id string) error {
	tx, e := r.begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	reader := New(r.db)
	reader.Resource = r.Resource
	run, e := reader.load(ctx, tx, id, "")
	if e != nil {
		return e
	}
	if run.status != "CANCEL_REQUESTED" {
		return nil
	}
	run.moduleStop = true
	if e = run.settle(ctx, tx, r.now()); e != nil {
		return e
	}
	if run.dispatched {
		return ErrUnsupported
	}
	return tx.Commit()
}

type execution struct {
	moduleStop                                      bool
	operationDeadline                               int64
	resource                                        ResourceHandler
	resources                                       object
	platform                                        bool
	limit                                           int64
	timedOut                                        bool
	delivery                                        *runledger.Delivery
	access                                          *taskworker.BuildAccess
	schedule                                        *runledger.Entry
	fence                                           *runledger.Fence
	flowName, environmentID                         string
	number                                          int64
	trigger                                         object
	owner, marker                                   string
	workspace                                       sql.NullString
	dispatched                                      bool
	id, project, graph, flow, status, configuration string
	parent, host                                    sql.NullString
	admitted                                        sql.NullInt64
	version                                         int64
	route                                           *route
	nodes                                           map[string]*nodeRun
}

func (run *execution) active() bool {
	switch run.status {
	case "QUEUED", "RUNNING", "WAITING", "CANCEL_REQUESTED":
		return true
	}
	return false
}

type nodeRun struct {
	waitingForTarget            bool
	task                        sql.NullString
	id, key, kind, name, status string
	started, finished           sql.NullInt64
	child, output               sql.NullString
}

func (r *Runner) load(ctx context.Context, tx *sql.Tx, id, project string) (*execution, error) {
	return r.loadSnapshot(ctx, tx, id, project, true)
}

func (r *Runner) loadSnapshot(ctx context.Context, tx *sql.Tx, id, project string, lock bool) (*execution, error) {
	// Always recover from the frozen publication, even if it is now retired.
	query := `select r.project_id,r.graph_id,r.version,r.flow_id,r.flow_name,r.status,r.parent_run_id,r.configuration_hash,
  r.execution_server_id,r.execution_admitted_at,r.inputs_json,v.definition_json,r.created_by,r.workspace_path,
  (r.task_id is not null or r.operation_schedule_run_id is not null
   or v.operation_plan_version_id is not null)
 from execution_flow_runs r join execution_graph_versions v on v.graph_id=r.graph_id and v.version=r.version
 where r.id=$1 and r.deleted_at is null`
	args := []any{id}
	if project != "" {
		query += " and r.project_id=$2"
		args = append(args, project)
	}
	if lock && r.db.Dialect == "postgres" {
		query += " for update of r"
	}
	run := &execution{id: id, nodes: map[string]*nodeRun{}}
	var snapshotJSON, definitionJSON string
	var external bool
	err := tx.QueryRowContext(ctx, query, args...).Scan(&run.project, &run.graph, &run.version, &run.flow, &run.flowName, &run.status, &run.parent, &run.configuration, &run.host, &run.admitted, &snapshotJSON, &definitionJSON, &run.owner, &run.workspace, &external)
	if err != nil {
		return nil, err
	}
	if !run.active() {
		return run, nil
	}
	var snapshot object
	var def struct {
		Flows []object `json:"flows"`
	}
	if external || json.Unmarshal([]byte(snapshotJSON), &snapshot) != nil || json.Unmarshal([]byte(definitionJSON), &def) != nil {
		return nil, ErrUnsupported
	}
	if snapshot["delivery"] != nil {
		var meta struct{ Delivery *runledger.Delivery }
		if json.Unmarshal([]byte(snapshotJSON), &meta) != nil || meta.Delivery == nil || meta.Delivery.Actor != run.owner || meta.Delivery.Environment != snapshot["resourceEnvironmentId"] {
			return nil, ErrUnsupported
		}
		run.delivery = meta.Delivery
	}
	if snapshot["buildAccess"] != nil {
		var meta struct{ BuildAccess *taskworker.BuildAccess }
		if json.Unmarshal([]byte(snapshotJSON), &meta) != nil || meta.BuildAccess == nil || meta.BuildAccess.Digest() == "" {
			return nil, ErrUnsupported
		}
		run.access = meta.BuildAccess
	}
	if snapshot["entrySchedule"] != nil {
		var meta struct{ EntrySchedule *runledger.Entry }
		if json.Unmarshal([]byte(snapshotJSON), &meta) != nil || meta.EntrySchedule == nil || len(meta.EntrySchedule.Group) != 64 || meta.EntrySchedule.Number < 1 {
			return nil, ErrUnsupported
		}
		run.schedule = meta.EntrySchedule
	}
	if snapshot["deploymentFence"] != nil {
		var meta struct{ DeploymentFence *runledger.Fence }
		if json.Unmarshal([]byte(snapshotJSON), &meta) != nil || meta.DeploymentFence == nil || len(meta.DeploymentFence.Key) != 64 {
			return nil, ErrUnsupported
		}
		run.fence = meta.DeploymentFence
	}
	run.resource = r.Resource
	run.resources = obj(obj(snapshot["simplified"])["resources"])
	run.platform = obj(obj(snapshot["simplified"])["placement"])["location"] == "PLATFORM"
	schedule := obj(obj(snapshot["simplified"])["scheduling"])
	if schedule["timeoutSeconds"] != nil {
		run.limit = seconds(schedule["timeoutSeconds"], 604800)
		if run.limit == 0 || !run.host.Valid && !run.platform {
			return nil, ErrUnsupported
		}
	}
	run.trigger = obj(snapshot["trigger"])
	run.environmentID = text(snapshot["resourceEnvironmentId"])
	run.number = seconds(snapshot["runNumber"], 1<<53-1)
	// The FIFO owner must be the server frozen in the plan. Missing or
	// replaced execution_server_id must not silently bypass that queue.
	if value := obj(snapshot["simplified"])["placement"]; value != nil {
		placement := obj(value)
		host := text(obj(placement["target"])["id"])
		if run.platform {
			if run.host.Valid || run.workspace.Valid || run.fence != nil || !plainConfig(placement, "location") || run.status != "QUEUED" && !run.admitted.Valid && run.status != "CANCEL_REQUESTED" && run.active() {
				return nil, ErrUnsupported
			}
		} else if placement["location"] != "TARGET" || host == "" || !run.host.Valid || host != run.host.String {
			return nil, ErrUnsupported
		}
	}
	var flow object
	for _, f := range def.Flows {
		if f["id"] == run.flow {
			if flow != nil {
				return nil, ErrUnsupported
			}
			flow = f
		}
	}
	if run.platform && flowsteps.Needs(flow).Server {
		return nil, ErrUnsupported
	}
	run.route, err = routing(flow, snapshot, true)
	if err != nil {
		return nil, err
	}
	for _, step := range run.route.steps {
		if step.Missing(r.HasModule) != "" {
			return nil, ErrUnsupported
		}
	}
	for _, def := range run.route.nodes {
		if def["type"] == "ITERATE" {
			if _, why := flowsteps.Probe(obj(def["iteration"]), r.HasModule); why != "" {
				return nil, ErrUnsupported
			}
		}
	}
	if program := run.route.commands; program != nil {
		run.marker = text(snapshot["commandToken"])
		if u, err := uuid.Parse(run.marker); err != nil || u.String() != run.marker {
			return nil, ErrUnsupported
		}
		if u, err := uuid.Parse(run.id); err != nil || u.String() != run.id {
			return nil, ErrUnsupported
		}
		if run.workspace.Valid && run.workspace.String != path.Join(program.Workspace.Root, program.Workspace.Slug, run.id) {
			return nil, ErrUnsupported
		}
	} else if run.workspace.Valid || snapshot["commandToken"] != nil {
		return nil, ErrUnsupported
	}
	// Check even a completed child's origin here, before cancellation could
	// commit a state that observeChild would be unable to settle.
	rows, err := tx.QueryContext(ctx, `select n.id,n.node_id,n.node_type,n.name,n.status,n.started_at,n.finished_at,n.child_run_id,n.output_json,
  n.task_id,(n.dispatch_json is not null),c.flow_id,coalesce(n.log,'')='等待同一部署目标释放写入权。'
  from execution_node_runs n left join execution_flow_runs c on c.id=n.child_run_id and c.parent_run_id=n.run_id
   and c.project_id=$2 and c.graph_id=$3 and c.version=$4 and c.deleted_at is null
  where n.run_id=$1 order by n.position`, id, run.project, run.graph, run.version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		n := &nodeRun{}
		var childFlow sql.NullString
		if err = rows.Scan(&n.id, &n.key, &n.kind, &n.name, &n.status, &n.started, &n.finished, &n.child, &n.output, &n.task, &external, &childFlow, &n.waitingForTarget); err != nil {
			return nil, err
		}
		modern := run.route.steps[n.key].Editor == "OPERATION"
		if modern && (n.task.Valid || !terminal(n.status) && (n.finished.Valid || !(n.status == "PENDING" && !n.child.Valid || n.status == "WAITING" && n.started.Valid))) {
			return nil, ErrUnsupported
		}
		if external || run.route.nodes[n.key]["type"] != n.kind || !modern && !n.valid() {
			return nil, ErrUnsupported
		}
		if n.task.Valid && n.kind != "RESOURCE_ACTION" && (!run.workspace.Valid || run.route.commands == nil || n.kind != "END" && len(run.route.commands.Steps[n.key]) == 0) {
			return nil, ErrUnsupported
		}
		if !modern && n.child.Valid && (!childFlow.Valid || run.route.nodes[n.key]["flowId"] != childFlow.String) {
			return nil, ErrUnsupported
		}
		run.nodes[n.key] = n
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(run.nodes) != len(run.route.nodes) {
		return nil, ErrUnsupported
	}
	if err = run.restoreDecisions(); err != nil {
		return nil, err
	}
	for _, n := range run.nodes {
		if n.child.Valid && run.route.steps[n.key].Editor == "OPERATION" {
			m := obj(run.route.nodes[n.key]["operationCall"])
			if e := operationLink(ctx, tx, id, n.id, n.child.String, text(m["operationId"]), seconds(m["revision"], 2147483647)); e != nil {
				return nil, e
			}
		}
	}
	if snapshot["operation"] != nil {
		if e := run.loadOperation(ctx, tx, obj(snapshot["operation"])); e != nil {
			return nil, e
		}
		return run, nil
	}
	if run.parent.Valid {
		var parentFlow, caller string
		err = tx.QueryRowContext(ctx, `select p.flow_id,n.node_id from execution_flow_runs p join execution_node_runs n on n.run_id=p.id
   where p.id=$1 and p.project_id=$2 and p.graph_id=$3 and p.version=$4 and p.id<>$5 and p.deleted_at is null
    and p.status in (`+active+`) and n.child_run_id=$5 and n.node_type='FLOW_CALL' and n.status='WAITING'`,
			run.parent.String, run.project, run.graph, run.version, id).Scan(&parentFlow, &caller)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrUnsupported
		}
		if err != nil {
			return nil, err
		}
		for _, f := range def.Flows {
			if f["id"] != parentFlow {
				continue
			}
			for _, value := range list(f["nodes"]) {
				n := obj(value)
				if n["id"] == caller && n["type"] == "FLOW_CALL" && n["flowId"] == run.flow {
					return run, nil
				}
			}
		}
		return nil, ErrUnsupported
	}
	return run, nil
}

func (n *nodeRun) valid() bool {
	if n.child.Valid && n.kind != "FLOW_CALL" {
		return false
	}
	if terminal(n.status) {
		return true
	}
	if n.finished.Valid {
		return false
	}
	if n.task.Valid {
		if n.kind == "RESOURCE_ACTION" {
			return n.status == "WAITING" && n.started.Valid
		}
		return n.status == "RUNNING" && n.started.Valid
	}
	if n.kind == "FLOW_CALL" {
		return n.child.Valid && n.status == "WAITING"
	}
	if n.status == "WAITING" {
		return n.started.Valid && (n.kind == "APPROVAL" || n.kind == "SOURCE_REVIEW" || n.kind == "DELAY" || n.kind == "CONFIRM" || n.kind == "ITERATE")
	}
	return n.status == "PENDING"
}

func terminal(status string) bool {
	switch status {
	case "SUCCESS", "FAILED", "TIMED_OUT", "PARTIAL_FAILED", "NEEDS_ATTENTION", "SKIPPED", "CANCELLED":
		return true
	}
	return false
}
