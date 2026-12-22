// Package taskworker runs the embedded executor against the existing task ledger.
package taskworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Yui100901/veyops/internal/buildreport"
	"github.com/Yui100901/veyops/internal/depcache"
	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/Yui100901/veyops/internal/modules"
	"github.com/Yui100901/veyops/internal/serverqueue"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/Yui100901/veyops/internal/tasknotice"
	"github.com/google/uuid"
)

var ErrLease = errors.New("task lease is no longer current")
var ErrOwner = errors.New("another SQLite worker owns the database")

const leaseTime = 60 * time.Second
const sqliteTime = 45 * time.Second
const ownerKey = "worker:sqlite-owner"
const prefix = "go-worker/"

type Queue struct {
	Plan               *modules.Plan
	reserved           *standaloneLease
	NodeActions        NodeActions
	CommandBatches     CommandBatches
	CheckNodeCommand   func(context.Context, *sql.Tx, string, []byte) error
	ServiceProtection  bool
	CheckAgentRepair   func(context.Context, *sql.Tx, string, []byte) error
	CheckAgentAction   func(context.Context, *sql.Tx, string, []byte) error
	RecordAgentFailure func(context.Context, *sql.Tx, string, int64) error
	GraphCommands      bool
	Schedules          bool
	ImageDownloads     bool
	ImageOperations    bool
	DockerFleet        bool
	AppTransfers       bool
	ImageRebuilds      bool
	ConfigFiles        bool
	db                 *store.Store
	owner              string
	clock              func() time.Time
}

func NewQueue(db *store.Store) *Queue {
	return &Queue{db: db, owner: prefix + uuid.NewString(), clock: time.Now}
}
func (q *Queue) now() int64 { return q.clock().UnixMilli() }
func (q *Queue) sql(s string) string {
	if q.db.Dialect == "sqlite" {
		return strings.ReplaceAll(s, "$", "?")
	}
	return s
}

type Job struct {
	commandRevoked              atomic.Bool
	commandBatch, stopOnFailure bool
	repair                      bool
	AgentAction                 bool
	ID, Kind, Owner, LogKey     string
	Attempt                     int
	Raw                         []byte
	graph                       *GraphCommand
	graphServer                 string
}
type Target struct {
	ID, Name, Host, Username, CredentialID, CredentialNonce, HostKeyFingerprint, DockerSocketPath string
	Port                                                                                          int
}
type Step struct {
	Key, Name, Command, FailurePolicy, Directory string
	Timeout                                      int
}
type Plan struct {
	Interactive             bool
	Targets                 []Target
	Steps                   []Step
	Strategy, FailurePolicy string
	MaxParallel, Timeout    int
	OperationChain          *Chain
	CanvasWorkspace         *CanvasWorkspace
	GraphCommand            *GraphCommand
}
type Binding struct {
	Target Target
	RowID  string
}

func one(r sql.Result, e error) error {
	if e != nil {
		return e
	}
	n, e := r.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return ErrLease
	}
	return nil
}

// TS and Go contend for the same SQLite singleton. Taking over a live owner
// is forbidden even when there are no active tasks at the instant of startup.
func (q *Queue) own(ctx context.Context) error {
	if q.db.Dialect != "sqlite" {
		if q.reserved != nil {
			return q.reserved.conn.PingContext(ctx)
		}
		return nil
	}
	t := q.now()
	owner, _ := json.Marshal(q.owner)
	r, e := q.db.ExecContext(ctx, `insert into system_settings(key,value_json,updated_at) values(?,?,?) on conflict(key) do update set value_json=excluded.value_json,updated_at=excluded.updated_at where system_settings.value_json=excluded.value_json or system_settings.updated_at<?`, ownerKey, string(owner), t, t-sqliteTime.Milliseconds())
	if e = one(r, e); errors.Is(e, ErrLease) {
		return ErrOwner
	}
	return e
}

// CheckOwner fences standalone graph writes with the same SQLite lease
// as ordinary task claims. A standalone PostgreSQL host must still own its session.
func (q *Queue) CheckOwner(ctx context.Context, tx *sql.Tx) error {
	return q.ownerOK(ctx, tx)
}
func (q *Queue) ownerOK(ctx context.Context, tx *sql.Tx) error {
	if q.db.Dialect != "sqlite" {
		return q.reserved.valid(ctx, tx)
	}
	owner, _ := json.Marshal(q.owner)
	var ok bool
	e := tx.QueryRowContext(ctx, "select exists(select 1 from system_settings where key=? and value_json=? and updated_at>=?)", ownerKey, string(owner), q.now()-sqliteTime.Milliseconds()).Scan(&ok)
	if e == nil && !ok {
		return ErrOwner
	}
	return e
}
func (q *Queue) release(ctx context.Context) error {
	if q.db.Dialect != "sqlite" {
		return nil
	}
	owner, _ := json.Marshal(q.owner)
	_, e := q.db.ExecContext(ctx, "delete from system_settings where key=? and value_json=?", ownerKey, string(owner))
	return e
}
func (q *Queue) imageDownloadTask() string {
	match := "json_extract(payload_json,'$.imageOperation.operation')='EXPORT' and json_extract(payload_json,'$.imageOperation.destination')='DOWNLOAD'"
	if q.db.Dialect == "postgres" {
		match = "payload_json::jsonb #>> '{imageOperation,operation}'='EXPORT' and payload_json::jsonb #>> '{imageOperation,destination}'='DOWNLOAD'"
	}
	return "(task_type='IMAGE_OPERATION' and " + match + ")"
}

func (q *Queue) eligible() string {
	// Graph and AI tasks retain their domain-specific finalization. Ordinary
	// scheduled snapshots join this queue when their scheduler is enabled.
	kinds := "null"
	if q.Plan.Has("operations") {
		kinds += " ,'COMMAND','OPERATION_PLAN'"
	}
	if q.AppTransfers && q.Plan.Allows("task", "APP_TRANSFER") {
		kinds += ",'APP_TRANSFER'"
	}
	if q.ServiceProtection && q.Plan.Allows("task", "SERVICE_PROTECTION") {
		kinds += ",'SERVICE_PROTECTION'"
	}
	if q.DockerFleet && q.Plan.Allows("task", "DOCKER_FLEET") {
		kinds += ",'DOCKER_FLEET'"
	}
	if q.ConfigFiles && q.Plan.Allows("task", "CONFIG_FILE") {
		kinds += ",'CONFIG_FILE'"
	}
	exclusions := "idempotency_key not like 'execution-flow:%' and idempotency_key not like 'ai-repair:%'"
	if q.CheckAgentAction == nil || !q.Plan.Has("ai") {
		exclusions += " and idempotency_key not like 'ai-action:%'"
	}
	if !q.Schedules {
		exclusions += " and idempotency_key not like 'operation-schedule:%'"
	}
	types := "task_type in (" + kinds + ")"
	if q.ImageOperations && q.Plan.Allows("task", "IMAGE_OPERATION") {
		expr := "json_extract(payload_json,'$.imageOperation.operation')"
		if q.db.Dialect == "postgres" {
			expr = "payload_json::jsonb #>> '{imageOperation,operation}'"
		}
		types = "(" + types + " or (task_type='IMAGE_OPERATION' and " + expr + " in ('PULL','PUSH','TAG','UNTAG','DELETE','IMPORT','EXPORT','MIGRATE','CREATE_CONTAINER')))"
	} else if q.ImageDownloads && q.Plan.Allows("task", "IMAGE_OPERATION") {
		types = "(" + types + " or " + q.imageDownloadTask() + ")"
	}
	common := types + " and origin='USER' and deleted_at is null and (idempotency_key is null or " + exclusions + ")"

	if q.db.Dialect == "postgres" {
		common += ` and not (payload_json::jsonb ?| array['aiRepair','graphModule','pipeline','simplifiedAction','environment'])`
	} else {
		common += ` and json_type(payload_json,'$.aiRepair') is null and json_type(payload_json,'$.graphModule') is null and json_type(payload_json,'$.pipeline') is null and json_type(payload_json,'$.simplifiedAction') is null and json_type(payload_json,'$.environment') is null`
	}
	if !q.Plan.Has("actions") {
		if q.db.Dialect == "postgres" {
			common += " and payload_json::jsonb->'nodeSource' is null"
		} else {
			common += " and json_type(payload_json,'$.nodeSource') is null"
		}
	}
	if q.ImageRebuilds && q.Plan.Allows("task", "IMAGE_REBUILD") {
		common = "((" + common + ") or (task_type='IMAGE_REBUILD' and origin='USER' and deleted_at is null and idempotency_key like 'image-rebuild:%'))"
	}
	if q.CheckAgentRepair != nil && q.Plan.Has("operations") && q.Plan.Has("ai") {
		marker := "json_extract(payload_json,'$.aiRepair.kind')"
		if q.db.Dialect == "postgres" {
			marker = "payload_json::jsonb #>> '{aiRepair,kind}'"
		}
		common = "((" + common + ") or (task_type='OPERATION_PLAN' and origin='USER' and deleted_at is null and idempotency_key like 'ai-repair:%' and " + marker + "='go-repair-v1'))"
	}
	if q.NodeActions != nil && q.Plan.Allows("task", "NODE_ACTION") {
		common = "((" + common + ") or " + q.nodeTask() + ")"
	}
	if q.GraphCommands && q.Plan.Allows("task", "GRAPH_MODULE") {
		return "((" + common + ") or (" + linkedGraphTask + "))"
	}
	return common
}
func (q *Queue) localRebuild() string {
	// A manager build has no SSH target. Never bypass FIFO for a remote
	// snapshot which lost its target, or any other zero-target job.
	manager := "json_type(payload_json,'$.imageRebuild')='object' and json_extract(payload_json,'$.imageRebuild.serverId') is null"
	if q.db.Dialect == "postgres" {
		manager = "jsonb_typeof(payload_json::jsonb->'imageRebuild')='object' and (payload_json::jsonb #>> '{imageRebuild,serverId}') is null"
	}
	return "task_type='IMAGE_REBUILD' and " + manager + " and not exists(select 1 from task_targets where task_id=tasks.id)"
}

func (q *Queue) claim(ctx context.Context) (*Job, error) {
	defer q.Plan.Admit()()
	tx, e := q.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	if e = q.ownerOK(ctx, tx); e != nil {
		return nil, e
	}
	t := q.now()
	order := " order by priority desc,created_at,id limit 1"
	if q.db.Dialect == "postgres" {
		order += " for update skip locked"
	}
	// Bind only the fixed fragment. SQLite JSON paths in eligible contain literal dollar signs.
	limit, e := hostLimit(ctx, tx)
	if e != nil {
		return nil, e
	}
	ready := q.sql(" and exists(select 1 from task_targets candidate where candidate.task_id=tasks.id and candidate.status='PENDING' and not exists(select 1 from (" + serverqueue.Waiting + ") earlier where earlier.server_id=candidate.server_id and (earlier.queued_at<coalesce(candidate.execution_queued_at,tasks.created_at) or (earlier.queued_at=coalesce(candidate.execution_queued_at,tasks.created_at) and earlier.id<candidate.id))) and (select count(*) from (" + serverqueue.Occupying + ") busy where busy.server_id=candidate.server_id)<$2)")
	if q.GraphCommands && q.Plan.Allows("task", "GRAPH_MODULE") {
		// Linked remote nodes inherit an already admitted flow slot. They
		// are deliberately absent from both serverqueue unions.
		cleanup := "json_extract(tasks.payload_json,'$.graphCommand.interruptedCleanup')=1"
		if q.db.Dialect == "postgres" {
			cleanup = "tasks.payload_json::jsonb #>> '{graphCommand,interruptedCleanup}'='true'"
		}
		ready = " and ((task_type='GRAPH_MODULE' and exists(select 1 from execution_node_runs n join execution_flow_runs r on r.id=n.run_id where n.task_id=tasks.id and (r.status='RUNNING' or (r.status='CANCEL_REQUESTED' and n.node_type='END' and " + cleanup + ")))) or (task_type<>'GRAPH_MODULE' " + ready + "))"
	}
	if q.ImageRebuilds && q.Plan.Allows("task", "IMAGE_REBUILD") {
		ready = " and ((" + q.localRebuild() + ") or (true " + ready + "))"
	}
	if q.NodeActions != nil && q.Plan.Allows("task", "NODE_ACTION") {
		ready = " and (" + nodeReady + " or (task_type<>'NODE_ACTION' " + ready + "))"
	}
	sel := "select id from tasks where status='PENDING' and available_at<=" + q.sql("$1") + " and " + q.eligible() + ready + order
	var id string
	if e = tx.QueryRowContext(ctx, sel, t, limit).Scan(&id); errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	j := Job{ID: id, Owner: q.owner}
	var key string
	e = tx.QueryRowContext(ctx, q.sql(`update tasks set status='RUNNING',lease_owner=$1,lease_expires_at=$2,heartbeat_at=$3,started_at=$3,updated_at=$3,attempt_count=attempt_count+1 where id=$4 and status='PENDING' returning task_type,attempt_count,payload_json,coalesce(log_file_key,''),coalesce(idempotency_key,'')`), q.owner, t+leaseTime.Milliseconds(), t, id).Scan(&j.Kind, &j.Attempt, &j.Raw, &j.LogKey, &key)
	j.repair = strings.HasPrefix(strings.ToLower(key), "ai-repair:")
	j.AgentAction = strings.HasPrefix(strings.ToLower(key), "ai-action:")
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	return &j, tx.Commit()
}

func (q *Queue) checkDispatch(ctx context.Context, tx *sql.Tx, j *Job) error {
	if !q.Plan.Allows("task", j.Kind) || ((j.AgentAction || j.repair) && !q.Plan.Has("ai")) {
		return ErrLease
	}
	if q.CheckNodeCommand != nil && (j.Kind == "COMMAND" || j.Kind == "OPERATION_PLAN") {
		if err := q.CheckNodeCommand(ctx, tx, j.ID, j.Raw); err != nil {
			j.commandRevoked.Store(true)
			return errors.New("命令授权或目标已变化，停止继续派发")
		}
	}
	if j.AgentAction {
		if q.CheckAgentAction == nil || !q.Plan.Has("ai") {
			return ErrLease
		}
		return q.CheckAgentAction(ctx, tx, j.ID, j.Raw)
	}
	if !j.repair {
		return nil
	}
	if q.CheckAgentRepair == nil {
		return ErrLease
	}
	return q.CheckAgentRepair(ctx, tx, j.ID, j.Raw)
}

// Every record of a side effect is fenced by its parent attempt in the same transaction.
func (q *Queue) change(ctx context.Context, j *Job, allowCancel bool, f func(*sql.Tx, string) error) error {
	tx, e := q.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = q.ownerOK(ctx, tx); e != nil {
		return e
	}
	// SQLite writers already hold BEGIN IMMEDIATE. PostgreSQL needs the row
	// lock until commit, but does not need a new row version for every packet.
	lock := "select status from tasks where id=$1 and attempt_count=$2 and lease_owner=$3 and status in ('RUNNING','CANCEL_REQUESTED') and lease_expires_at>$4"
	if q.db.Dialect == "postgres" {
		lock += " for no key update"
	}
	var status string
	e = tx.QueryRowContext(ctx, q.sql(lock), j.ID, j.Attempt, j.Owner, q.now()).Scan(&status)
	if errors.Is(e, sql.ErrNoRows) {
		return ErrLease
	}
	if e != nil {
		return e
	}
	if !allowCancel && status != "RUNNING" {
		return context.Canceled
	}
	if !allowCancel && j.Kind == "GRAPH_MODULE" {
		if e = q.checkGraphCommand(ctx, tx, j); e != nil {
			return e
		}
	}
	if e = f(tx, status); e != nil {
		return e
	}
	return tx.Commit()
}
func (q *Queue) renew(ctx context.Context, j *Job) (bool, error) {
	cancel := false
	e := q.change(ctx, j, true, func(tx *sql.Tx, status string) error {
		t := q.now()
		cancel = status == "CANCEL_REQUESTED"
		_, e := tx.ExecContext(ctx, q.sql("update tasks set heartbeat_at=$1,lease_expires_at=$2 where id=$3"), t, t+leaseTime.Milliseconds(), j.ID)
		return e
	})
	return cancel, e
}
func (q *Queue) beginStep(ctx context.Context, j *Job, b Binding, s Step, index int, logHeader func(*sql.Tx) error) (string, error) {
	return q.beginStepAttempt(ctx, j, b, s, index, 0, logHeader)
}
func (q *Queue) beginStepAttempt(ctx context.Context, j *Job, b Binding, s Step, index, attempt int, logHeader func(*sql.Tx) error) (string, error) {
	id := uuid.NewString()
	key := s.Key
	if key == "" {
		key = stepKey(index, s.Name)
	}
	input, _ := json.Marshal(map[string]any{"name": s.Name, "timeout": s.Timeout})
	e := q.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
		if err := q.checkDispatch(ctx, tx, j); err != nil {
			return err
		}
		if j.graph != nil && j.graph.BuildDigest != "" {
			if err := q.auditBuildGrant(ctx, tx, j, key); err != nil {
				return err
			}
		}
		if attempt > 0 {
			key += fmt.Sprintf(".retry.%d", attempt)
			index += attempt
		}
		_, e := tx.ExecContext(ctx, q.sql(`insert into task_steps(id,task_id,task_target_id,execution_target_key,step_key,step_order,step_type,status,input_json,started_at) values($1,$2,$3,$4,$5,$6,'SSH_COMMAND','RUNNING',$7,$8)`), id, j.ID, b.RowID, b.Target.ID, key, index, string(input), q.now())
		if e != nil || logHeader == nil {
			return e
		}
		return logHeader(tx)
	})
	return id, e
}

type FleetReceipt struct {
	Item, Status, Message, Digest string
}
type Result struct {
	Cache                  *depcache.Receipt
	Reports                []buildreport.Summary
	Fleet                  *FleetReceipt
	Status, Phase, Message string
	ImageArchive           *imagearchive.Evidence
	ImageOperation         map[string]string
	Exit                   *int
}

func success() Result { v := 0; return Result{Status: "SUCCESS", Exit: &v} }
func (q *Queue) receipt(ctx context.Context, j *Job, id string, step bool, r Result) error {
	return q.change(ctx, j, true, func(tx *sql.Tx, _ string) error {
		return q.writeReceipt(ctx, tx, j, id, step, r)
	})
}

// Record the terminal step and its target under one lease fence.
func (q *Queue) finishTarget(ctx context.Context, j *Job, step, target string, stepResult, targetResult Result) error {
	return q.change(ctx, j, true, func(tx *sql.Tx, _ string) error {
		if err := q.writeReceipt(ctx, tx, j, step, true, stepResult); err != nil {
			return err
		}
		if j.Kind == "DOCKER_FLEET" && targetResult.Fleet != nil {
			r := targetResult.Fleet
			if err := one(tx.ExecContext(ctx, q.sql("update docker_fleet_items set status=$1,message=$2,digest=nullif($3,''),observed_at=$4 where id=$5 and task_id=$6 and status in ('QUEUED','RUNNING')"), r.Status, r.Message, r.Digest, q.now(), r.Item, j.ID)); err != nil {
				return err
			}
		}
		return q.writeReceipt(ctx, tx, j, target, false, targetResult)
	})
}
func (q *Queue) writeReceipt(ctx context.Context, tx *sql.Tx, j *Job, id string, step bool, r Result) error {
	table := "task_targets"
	var body any
	summary := ""
	if step {
		table = "task_steps"
		if r.Message != "" || len(r.Reports) > 0 || r.Cache != nil {
			details := map[string]any{}
			if r.Cache != nil && r.Cache.Valid() {
				details["dependencyCache"] = r.Cache
			}
			if r.Message != "" {
				details["error"] = r.Message
			}
			if len(r.Reports) > 0 {
				details["reports"] = r.Reports
			}
			b, _ := json.Marshal(details)
			body = string(b)
		}
	} else {
		if r.Phase != "" {
			b, _ := json.Marshal(map[string]string{"sshFailure": r.Phase})
			body = string(b)
		}
		summary = ",error_summary=nullif($7,'')"
	}
	if r.ImageOperation != nil {
		raw, err := json.Marshal(map[string]any{"imageOperation": r.ImageOperation, "message": r.Message})
		if err != nil {
			return err
		}
		body = string(raw)
	}
	if r.ImageArchive != nil {
		b, e := json.Marshal(map[string]any{"imageArchive": r.ImageArchive})
		if e != nil {
			return e
		}
		body = string(b)
	}
	args := []any{r.Status, r.Exit, body, q.now(), id, j.ID}
	if !step {
		args = append(args, r.Message)
	}
	return one(tx.ExecContext(ctx, q.sql("update "+table+" set status=$1,exit_code=$2,result_json=$3,finished_at=$4"+summary+" where id=$5 and task_id=$6 and status='RUNNING'"), args...))
}

func (q *Queue) settle(ctx context.Context, tx *sql.Tx, id, forced string, cancelled bool) error {
	t := q.now()
	if _, e := tx.ExecContext(ctx, q.sql("delete from interactive_command_inputs where task_target_id in (select id from task_targets where task_id=$1)"), id); e != nil {
		return e
	}
	// Prior completed targets survive recovery. Intent without a receipt is ambiguous.
	_, e := tx.ExecContext(ctx, q.sql(`update task_steps set status='NEEDS_ATTENTION',finished_at=$1,result_json='{"error":"执行结果需核查"}' where task_id=$2 and status='RUNNING'`), t, id)
	if e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, q.sql(`update task_targets set status=case when status='RUNNING' then 'NEEDS_ATTENTION' else 'CANCELLED' end,finished_at=$1,error_summary=case when status='RUNNING' then '执行结果需核查' else '未执行' end where task_id=$2 and status in ('PENDING','RUNNING')`), t, id)
	if e != nil {
		return e
	}
	rows, e := tx.QueryContext(ctx, q.sql("select status,count(*) from task_targets where task_id=$1 group by status"), id)
	if e != nil {
		return e
	}
	counts := map[string]int{}
	total := 0
	for rows.Next() {
		var s string
		var n int
		if e = rows.Scan(&s, &n); e != nil {
			rows.Close()
			return e
		}
		counts[s] = n
		total += n
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	status := "FAILED"
	switch {
	case forced != "":
		status = forced
	case counts["NEEDS_ATTENTION"] > 0:
		status = "NEEDS_ATTENTION"
	case cancelled:
		status = "CANCELLED"
	case total > 0 && counts["SUCCESS"] == total:
		status = "SUCCESS"
	case counts["SUCCESS"] > 0:
		status = "PARTIAL_FAILED"
	case counts["TIMED_OUT"] > 0:
		status = "TIMED_OUT"
	}
	var msg any
	if status != "SUCCESS" {
		msg = "部分目标未成功执行"
		if status == "NEEDS_ATTENTION" {
			msg = "执行进程中断或远端结果不确定，请核查"
		}
	}
	result, _ := json.Marshal(map[string]int{"total": total, "success": counts["SUCCESS"]})
	var kind string
	e = tx.QueryRowContext(ctx, q.sql("update tasks set status=$1,finished_at=$2,updated_at=$2,lease_owner=null,lease_expires_at=null,error_summary=$3,result_json=$4 where id=$5 returning task_type"), status, t, msg, string(result), id).Scan(&kind)
	if e == nil && kind == "COMMAND" && q.CommandBatches != nil {
		e = q.CommandBatches.SettleCommandBatches(ctx, tx, id, cancelled)
	}
	if e == nil && q.RecordAgentFailure != nil && q.Plan.Allows("subscription", "task.failure") && (kind == "PIPELINE" || kind == "GRAPH_MODULE" || kind == "IMAGE_REBUILD") && status != "SUCCESS" && status != "CANCELLED" {
		e = q.RecordAgentFailure(ctx, tx, id, t)
	}
	if e != nil || (kind != "PIPELINE" && kind != "SERVICE_PROTECTION") {
		return e
	}
	return tasknotice.Record(ctx, tx, q.db.Dialect, id, t)
}

// FinishDrain fences an expired non-device attempt without retrying it.
// The caller already verified the worker lease and locked the task.
func (q *Queue) FinishDrain(ctx context.Context, tx *sql.Tx, id, kind string) error {
	if kind == "CONFIG_FILE" {
		if e := q.recoverFileReceipts(ctx, tx, id); e != nil {
			return e
		}
	}
	return q.settle(ctx, tx, id, "NEEDS_ATTENTION", true)
}

func (q *Queue) finish(ctx context.Context, j *Job, forced string) error {
	return q.change(ctx, j, true, func(tx *sql.Tx, status string) error {
		if j.commandRevoked.Load() {
			// Completed receipts stand, unsent work is cancelled and a
			// started step with no receipt remains indeterminate.
			forced = ""
			if _, err := tx.ExecContext(ctx, q.sql(`insert into audit_logs(id,actor_type,action,resource_type,resource_id,details_json,created_at)
                values($1,'SYSTEM','node.command.blocked','task',$2,'{}',$3)`), uuid.NewString(), j.ID, q.now()); err != nil {
				return err
			}
		}
		return q.settle(ctx, tx, j.ID, forced, status == "CANCEL_REQUESTED")
	})
}
func (q *Queue) recover(ctx context.Context) error {
	defer q.Plan.Admit()()
	tx, e := q.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = q.ownerOK(ctx, tx); e != nil {
		return e
	}
	query := "select id,status,task_type from tasks where " + q.eligible() +
		q.sql(` and lease_owner like 'go-worker/%' and status in ('RUNNING','CANCEL_REQUESTED') and lease_expires_at<=$1 order by lease_expires_at,id limit 50`)
	if q.db.Dialect == "postgres" {
		query += " for update skip locked"
	}
	rows, e := tx.QueryContext(ctx, query, q.now())
	if e != nil {
		return e
	}
	var list [][3]string
	for rows.Next() {
		var v [3]string
		if e = rows.Scan(&v[0], &v[1], &v[2]); e != nil {
			rows.Close()
			return e
		}
		list = append(list, v)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, v := range list {
		if v[2] == "NODE_ACTION" {
			if e = q.NodeActions.SettleNodeAction(ctx, tx, v[0], v[1] == "CANCEL_REQUESTED", true); e != nil {
				return e
			}
			continue
		}
		if v[2] == "CONFIG_FILE" {
			if e = q.recoverFileReceipts(ctx, tx, v[0]); e != nil {
				return e
			}
		}
		var unfinished int
		if e = tx.QueryRowContext(ctx, q.sql("select count(*) from task_targets where task_id=$1 and status in ('PENDING','RUNNING')"), v[0]).Scan(&unfinished); e != nil {
			return e
		}
		forced := ""
		if unfinished > 0 || v[2] == "IMAGE_REBUILD" || v[2] == "SERVICE_PROTECTION" {
			forced = "NEEDS_ATTENTION"
		}
		if e = q.settle(ctx, tx, v[0], forced, v[1] == "CANCEL_REQUESTED"); e != nil {
			return e
		}
	}
	return tx.Commit()
}
