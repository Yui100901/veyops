package graphadvance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"time"

	"github.com/Yui100901/veyops/internal/flowruntime"
	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/Yui100901/veyops/internal/workspace"
	"github.com/google/uuid"
)

// Initialization is exclusive. Once the workspace exists only disjoint build
// subdirectories may be used at the same time. Shell scripts own the whole tree.
func (run *execution) commandReady(n *nodeRun) bool {
	var occupied []string
	initialized := false
	for _, other := range run.nodes {
		if !other.task.Valid || other.kind == "RESOURCE_ACTION" {
			continue
		}
		if terminal(other.status) {
			initialized = initialized || other.status == "SUCCESS"
			continue
		}
		if n.kind != "BUILD" || other.kind != "BUILD" {
			return false
		}
		occupied = append(occupied, run.route.commands.Steps[other.key][0].Directory)
	}
	if len(occupied) == 0 {
		return true
	}
	return initialized && flowruntime.Available(run.route.commands.Steps[n.key][0].Directory, occupied)
}

func commandKey(n *nodeRun) string { return "execution-flow:" + n.id + ":go-command-v1" }

// Called with the parent run locked. The node link, worker task, target,
// workspace claim and audit are committed together. No network I/O in this tx.
func (run *execution) enqueueCommand(ctx context.Context, tx *sql.Tx, n *nodeRun, now int64, cleanup bool) error {
	cmds := run.route.commands
	if cmds == nil || n.status != "PENDING" || n.task.Valid {
		return ErrUnsupported
	}
	if !run.commandReady(n) {
		return nil
	}
	t := cmds.Target
	var platform string
	err := tx.QueryRowContext(ctx, `select coalesce(s.os_type,'') from servers s join credentials c on c.id=s.credential_id
 join projects p on p.id=$1 join users u on u.id=$2
 where s.id=$3 and s.is_active=1 and s.host=$4 and s.port=$5 and s.username=$6 and s.host_key_fingerprint=$7
 and c.id=$8 and c.nonce=$9 and c.status='ACTIVE' and c.type in ('SSH_KEY','SSH_PASSWORD')
 and p.deleted_at is null and u.status='ACTIVE' and u.role in ('ADMIN','OPERATOR') and u.must_change_password=0`,
		run.project, run.owner, t.ID, t.Host, t.Port, t.Username, t.HostKeyFingerprint, t.CredentialID, t.CredentialNonce).Scan(&platform)
	current := err == nil
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if workspace.WindowsTarget(platform) {
		return n.write(ctx, tx, "FAILED", workspace.UnsupportedWindows, nil, millis(now), millis(now), nil)
	}
	if current && cmds.Workspace.ServiceID != "" {
		var ids []string
		for _, input := range cmds.Inputs {
			ids = append(ids, input.DefinitionID)
		}
		slug, runtime, err := taskworker.CheckGraphService(ctx, tx, run.project, cmds.Workspace.ServiceID, ids)
		if err != nil && !errors.Is(err, taskworker.ErrLease) {
			return err
		}
		if err != nil || slug != cmds.Workspace.Variables["VEYOPS_SERVICE_SLUG"] || runtime != cmds.Workspace.Variables["VEYOPS_SERVICE_RUNTIME_NAME"] {
			return n.write(ctx, tx, "FAILED", "项目服务或产物关联已变化，未发送命令。", nil, millis(now), millis(now), nil)
		}
	}
	if current {
		if err = taskworker.CheckGraphAutomation(ctx, tx, run.id); errors.Is(err, taskworker.ErrLease) {
			return n.write(ctx, tx, "FAILED", "自动执行授权已失效，未发送命令。", nil, millis(now), millis(now), nil)
		} else if err != nil {
			return err
		}
	}
	if !current {
		return n.write(ctx, tx, "FAILED", "执行身份、服务器或凭据已变化，未发送命令。", nil, millis(now), millis(now), nil)
	}
	reviews, err := run.commandReviews(n.key)
	if err == nil {
		err = taskworker.CheckGraphReviews(ctx, tx, run.id, reviews)
	}
	if errors.Is(err, taskworker.ErrLease) {
		return n.write(ctx, tx, "FAILED", "源码审核范围或审核人权限已变化，未发送命令。", nil, millis(now), millis(now), nil)
	}
	if err != nil {
		return err
	}
	if !cleanup {
		if err = run.delivery.Check(ctx, tx); err != nil {
			if !errors.Is(err, runledger.ErrGrant) {
				return err
			}
			if e := run.audit(ctx, tx, now, "", "artifact.delivery.reject", object{"nodeId": n.key}); e != nil {
				return e
			}
			return n.write(ctx, tx, "FAILED", "产物来源或授权范围已变化，未发送命令。", nil, millis(now), millis(now), nil)
		}
		if err = runledger.CheckBoundary(ctx, tx, run.id, run.fence); errors.Is(err, runledger.ErrGrant) || errors.Is(err, runledger.ErrChanged) {
			if auditErr := run.audit(ctx, tx, now, "", "deployment.reject", object{"nodeId": n.key, "reason": err.Error()}); auditErr != nil {
				return auditErr
			}
			return n.write(ctx, tx, "NEEDS_ATTENTION", err.Error(), nil, millis(now), millis(now), nil)
		} else if err != nil {
			return err
		}
	}
	if f := run.fence; f != nil && slices.Contains(f.Writes, n.key) {
		err = f.Acquire(ctx, tx, run.id, now)
		details := object{"key": f.Key, "nodeId": n.key, "sourceOrder": f.Order, "approval": f.Approval}
		switch err {
		case nil:
			if err = run.audit(ctx, tx, now, "", "deployment.acquire", details); err != nil {
				return err
			}
		case runledger.ErrBusy:
			if n.waitingForTarget {
				return nil
			}
			if err = run.audit(ctx, tx, now, "", "deployment.wait", details); err != nil {
				return err
			}
			return n.write(ctx, tx, "PENDING", "等待同一部署目标释放写入权。", nil, n.started, n.finished, nil)
		case runledger.ErrChanged, runledger.ErrUnknown, runledger.ErrOlder, runledger.ErrSource, runledger.ErrGrant:
			details["reason"] = err.Error()
			if auditErr := run.audit(ctx, tx, now, "", "deployment.reject", details); auditErr != nil {
				return auditErr
			}
			return n.write(ctx, tx, "NEEDS_ATTENTION", err.Error(), nil, millis(now), millis(now), nil)
		default:
			return err
		}
	}
	first := !run.workspace.Valid
	if first {
		if cleanup {
			return ErrUnsupported
		}
		run.workspace = sql.NullString{Valid: true, String: path.Join(cmds.Workspace.Root, cmds.Workspace.Slug, run.id)}
		var id string
		if err := tx.QueryRowContext(ctx, "update execution_flow_runs set workspace_path=$1 where id=$2 and workspace_path is null returning id", run.workspace.String, run.id).Scan(&id); err != nil {
			return err
		}
	}
	steps := cmds.Steps[n.key]
	title := n.name
	binding := taskworker.GraphCommand{Reviews: reviews, ServiceID: cmds.Workspace.ServiceID, RunID: run.id, NodeRowID: n.id, Token: run.marker, First: first, Cleanup: cleanup}
	if cmds.History != nil && n.kind == "CHECKOUT" && !first {
		return n.write(ctx, tx, "SUCCESS", "已从历史目录还原，跳过代码拉取。", object{"checkoutSkipped": "HISTORICAL_WORKSPACE", "sources": cmds.checkoutOutput()}, millis(now), millis(now), nil)
	}
	if first && cmds.History != nil {
		binding.History = cmds.History
		if n.kind != "CHECKOUT" {
			steps = append([]taskworker.Step{historyStep()}, steps...)
		}
	}
	if n.kind != "END" && n.kind != "CHECKOUT" {
		binding.Inputs = cmds.Inputs
		for _, i := range cmds.Inputs {
			if i.Source != "CURRENT" && binding.History == nil {
				steps = append([]taskworker.Step{{Key: "materialize", Name: "核验并准备输入产物", Command: ":", Timeout: 1800}}, steps...)
				break
			}
		}
	}
	if cleanup {
		title = "清理执行工作区"
		steps = []taskworker.Step{{Key: "cleanup", Name: title, Command: ":", Timeout: 120}}
	}
	if n.kind == "END" && run.status != "CANCEL_REQUESTED" && cmds.captures() && run.join(n).State == "ready" {
		title = "核验并登记工作区产物"
		binding.Outputs, binding.Images = cmds.Outputs, cmds.Images
		steps = append([]taskworker.Step{{Key: "capture", Name: title, Command: ":", Timeout: 1800}}, steps...)
	}
	// Keep the task payload in the existing lower-camel API representation.
	programs := make([]object, 0, len(steps))
	for _, s := range steps {
		programs = append(programs, object{"key": s.Key, "name": s.Name, "command": s.Command, "directory": s.Directory, "timeout": s.Timeout})
	}
	binding.InterruptedCleanup = cleanup && run.status == "CANCEL_REQUESTED"
	if !binding.InterruptedCleanup {
		binding.Deadline = run.deadline()
	}
	binding.Cache = cmds.Caches[n.key]
	binding.Reports = cmds.Reports[n.key]
	binding.Retry = cmds.Retries[n.key]
	binding.Checkout = n.kind == "CHECKOUT"
	if !cleanup && (n.kind == "SHELL" || n.kind == "CHECK" || n.kind == "BUILD") {
		binding.EnvironmentDigest = cmds.EnvironmentDigest
		binding.BuildDigest = run.access.ForNode(n.key)
	}
	binding.Build = cmds.Builds[n.key]

	payload := object{"graphCommand": binding,
		"canvasWorkspace": run.commandWorkspace(), "steps": programs, "strategy": "SEQUENTIAL", "timeout": 300, "failurePolicy": "STOP", "maxParallel": 1,
		"targets": []object{{"id": t.ID, "name": t.Name, "host": t.Host, "port": t.Port, "username": t.Username, "hostKeyFingerprint": t.HostKeyFingerprint, "credentialId": t.CredentialID, "credentialNonce": t.CredentialNonce, "dockerSocketPath": t.DockerSocketPath}}}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	id := uuid.NewString()
	logKey := time.UnixMilli(now).UTC().Format("logs/2006/01/") + id + ".log"
	_, err = tx.ExecContext(ctx, `insert into tasks(id,task_type,name,created_by,project_id,service_id,idempotency_key,payload_json,created_at,updated_at,available_at,log_file_key)
 values($1,'GRAPH_MODULE',$2,$3,$4,nullif($5,''),$6,$7,$8,$8,$8,$9)`, id, title, run.owner, run.project, binding.ServiceID, commandKey(n), string(data), now, logKey)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `insert into task_targets(id,task_id,server_id,execution_queued_at,server_name_snapshot,host_snapshot,port_snapshot,username_snapshot,credential_id_snapshot,fingerprint_snapshot)
 values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, uuid.NewString(), id, t.ID, now, t.Name, t.Host, t.Port, t.Username, t.CredentialID, t.HostKeyFingerprint)
	if err != nil {
		return err
	}
	if err = n.write(ctx, tx, "RUNNING", "任务已入队。", nil, millis(now), sql.NullInt64{}, nil); err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, `update execution_node_runs set task_id=$1 where id=$2 and run_id=$3 and status='RUNNING' and task_id is null returning task_id`, id, n.id, run.id).Scan(&n.task); err != nil {
		return err
	}
	run.dispatched = true
	return run.audit(ctx, tx, now, run.owner, "execution-flow.command.queued", object{"taskId": id, "nodeId": n.key, "serverId": t.ID})
}

func (run *execution) observeCommand(ctx context.Context, tx *sql.Tx, n *nodeRun, now int64) error {
	var status string
	var started, finished sql.NullInt64
	err := tx.QueryRowContext(ctx, `select status,started_at,finished_at from tasks where id=$1 and task_type='GRAPH_MODULE'
 and project_id=$2 and created_by=$3 and idempotency_key=$4 and deleted_at is null`, n.task.String, run.project, run.owner, commandKey(n)).Scan(&status, &started, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnsupported
	}
	if err != nil {
		return err
	}
	if !terminal(status) && run.status == "CANCEL_REQUESTED" && n.kind == "END" {
		var raw string
		var plan struct{ GraphCommand taskworker.GraphCommand }
		if err = tx.QueryRowContext(ctx, "select payload_json from tasks where id=$1", n.task.String).Scan(&raw); err != nil {
			return err
		}
		if json.Unmarshal([]byte(raw), &plan) == nil && plan.GraphCommand.InterruptedCleanup && plan.GraphCommand.Cleanup {
			return nil
		}
	}
	if !terminal(status) && run.status == "CANCEL_REQUESTED" {
		err = tx.QueryRowContext(ctx, `update tasks set status=case when status='PENDING' then 'CANCELLED' else 'CANCEL_REQUESTED' end,
 cancel_requested_at=coalesce(cancel_requested_at,$1),updated_at=$1,finished_at=case when status='PENDING' then $1 else finished_at end
 where id=$2 and status in ('PENDING','RUNNING','CANCEL_REQUESTED') returning status,finished_at`, now, n.task.String).Scan(&status, &finished)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if status == "CANCELLED" {
			if _, err = tx.ExecContext(ctx, "update task_targets set status='CANCELLED',finished_at=$1 where task_id=$2 and status='PENDING'", now, n.task.String); err != nil {
				return err
			}
		}
	}
	if !terminal(status) {
		return nil
	}
	if !started.Valid {
		started = n.started
	}
	if !finished.Valid {
		finished = millis(now)
	}
	out := object{"taskId": n.task.String}
	if build := run.route.commands.Builds[n.key]; build != nil && status == "SUCCESS" {
		var receipt taskworker.GraphBuildReceipt
		if !n.output.Valid || json.Unmarshal([]byte(n.output.String), &receipt) != nil || !receipt.Valid(*build) {
			return n.write(ctx, tx, "NEEDS_ATTENTION", "镜像构建回执不完整，请核查目标机。", out, started, finished, nil)
		}
		out["imageId"], out["engineId"], out["platform"], out["buildInputs"] = receipt.ImageID, receipt.EngineID, receipt.Platform, receipt.BuildInputs
	}
	if n.kind == "CHECKOUT" && status == "SUCCESS" {
		out["sources"] = run.route.commands.checkoutOutput()
		if run.route.commands.History != nil {
			out["checkoutSkipped"] = "HISTORICAL_WORKSPACE"
		}
	}
	if n.kind == "END" && status == "SUCCESS" {
		var cleaned bool
		if err := tx.QueryRowContext(ctx, "select exists(select 1 from task_steps where task_id=$1 and step_key='cleanup' and status='SUCCESS')", n.task.String).Scan(&cleaned); err != nil {
			return err
		}
		if cleaned {
			if _, err = tx.ExecContext(ctx, "update execution_flow_runs set workspace_cleaned_at=$1 where id=$2", finished, run.id); err != nil {
				return err
			}
		}
		if run.status == "CANCEL_REQUESTED" || run.join(n).State != "ready" {
			status = "SKIPPED"
		}
		out["sources"], out["artifactIds"] = []string{}, []string{}
		if status == "SUCCESS" && run.route.commands.captures() {
			ok, err := run.captureResult(ctx, tx, n, out)
			if err != nil {
				return err
			}
			if !ok {
				return n.write(ctx, tx, "NEEDS_ATTENTION", "产物登记回执不完整，请核查执行目录。", out, started, finished, nil)
			}
		}
	}
	message := "任务已结束，请查看任务日志。"
	if run.timedOut && n.kind != "END" && finished.Int64 >= run.deadline() {
		message = "已到达整链时限，请核对任务回执和远端状态。"
		if status == "CANCELLED" {
			status = "TIMED_OUT"
		}
	}
	return n.write(ctx, tx, status, message, out, started, finished, nil)
}

// Wait for all siblings before cleanup, including branches upstream of a
// skipped JOIN. Do not issue destructive work after an ambiguous SSH outcome.
func (run *execution) completeWorkspace(ctx context.Context, tx *sql.Tx, n *nodeRun, now int64, gate string) error {
	failure, uncertain := false, false
	for _, other := range run.nodes {
		if n == other {
			continue
		}
		if !terminal(other.status) {
			return nil
		}
		if other.status != "SUCCESS" && other.status != "SKIPPED" {
			failure = true
		}
		if other.status == "NEEDS_ATTENTION" || other.status == "TIMED_OUT" || other.status == "CANCELLED" {
			uncertain = true
		}
	}
	retention := run.route.commands.Workspace.Retention
	cleanup := !uncertain && (retention == "ALWAYS_CLEAN" || retention == "KEEP_ON_FAILURE" && !failure && gate == "ready")
	if uncertain && gate == "ready" && run.route.commands.captures() {
		return n.write(ctx, tx, "NEEDS_ATTENTION", "工作区动作结果不明，已保留现场。", nil, millis(now), millis(now), nil)
	}
	if cleanup || gate == "ready" && run.route.commands.captures() {
		return run.enqueueCommand(ctx, tx, n, now, cleanup)
	}
	if gate != "ready" {
		return n.write(ctx, tx, "SKIPPED", "上游节点未成功，已保留工作区。", nil, n.started, millis(now), nil)
	}
	return n.write(ctx, tx, "SUCCESS", "已保留执行工作区。", object{"sources": []string{}, "artifactIds": []string{}}, millis(now), millis(now), nil)
}
