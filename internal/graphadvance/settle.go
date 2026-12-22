package graphadvance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/flowjoin"
	"github.com/Yui100901/veyops/internal/flowruntime"
	"github.com/Yui100901/veyops/internal/flowsteps"
)

// Match the task log filter for graph-authored messages and node names.
var privateValue = regexp.MustCompile(`(?i)((?:password|api[_-]?key|access[_-]?token|secret)[\s\p{Z}\x0b\x{feff}]*[=:][\s\p{Z}\x0b\x{feff}]*)[^\s\p{Z}\x0b\x{feff}]+`)

func millis(v int64) sql.NullInt64 { return sql.NullInt64{Int64: v, Valid: true} }

// Change a node once, keeping the row version we actually observed. No
// partially advanced siblings survive an error or an invalid child receipt.
func (n *nodeRun) write(ctx context.Context, tx *sql.Tx, status, log string, output object, started, finished sql.NullInt64, evidence *string) error {
	var raw *string
	if output != nil {
		data, err := json.Marshal(output)
		if err != nil {
			return err
		}
		str := string(data)
		raw = &str
	}
	// JSON permits escaped NULs, PostgreSQL text does not. A log message
	// from an old publication must not strand the server's FIFO head.
	log = strings.ReplaceAll(privateValue.ReplaceAllString(log, "$1[REDACTED]"), "\x00", "\uFFFD")
	result, err := tx.ExecContext(ctx, `update execution_node_runs set status=$1,log=$2,output_json=$3,started_at=$4,finished_at=$5,
  evidence_json=coalesce($6,evidence_json) where id=$7 and status=$8 and coalesce(task_id,'')=$9 and dispatch_json is null`,
		status, log, raw, started, finished, evidence, n.id, n.status, n.task.String)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count != 1 {
		return ErrUnsupported
	}
	n.started, n.finished, n.status = started, finished, status
	n.output = sql.NullString{}
	if raw != nil {
		n.output = sql.NullString{String: *raw, Valid: true}
	}
	return nil
}

func (run *execution) settle(ctx context.Context, tx *sql.Tx, now int64) error {
	if err := run.enforceDeadline(ctx, tx, now); err != nil {
		return err
	}
	plan := run.route
	statuses := make([]string, 0, len(plan.Order))
	for _, key := range plan.Order {
		n := run.nodes[key]
		if !terminal(n.status) {
			if err := run.step(ctx, tx, n, now); err != nil {
				return err
			}
		}
		statuses = append(statuses, n.status)
	}
	state := flowruntime.Outcome(statuses, run.status == "CANCEL_REQUESTED", false, run.nodes[plan.end].status == "SUCCESS")
	if run.timedOut && state.Finished && state.Status != "NEEDS_ATTENTION" {
		state.Status = "TIMED_OUT"
	}
	// An explicitly required check excluded by routing cannot turn a
	// successful write into a successful upstream event.
	if f := run.fence; state.Finished && state.Status == "SUCCESS" && f != nil && f.Verification != "" {
		for _, key := range f.Writes {
			if w := run.nodes[key]; w != nil && w.status == "SUCCESS" && (run.nodes[f.Verification] == nil || run.nodes[f.Verification].status != "SUCCESS") {
				state.Status = "FAILED"
			}
		}
	}
	if state.Status == run.status {
		return nil
	}
	result, err := tx.ExecContext(ctx, `update execution_flow_runs set status=$1,finished_at=$2 where id=$3 and status=$4 and deleted_at is null`,
		state.Status, sql.NullInt64{Int64: now, Valid: state.Finished}, run.id, run.status)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count != 1 {
		return ErrUnsupported
	}
	run.status = state.Status
	if state.Finished && run.schedule != nil {
		if err = run.schedule.Done(ctx, tx, run.id); err != nil {
			return err
		}
	}
	if f := run.fence; state.Finished && f != nil {
		wrote, unknown := false, false
		for _, key := range f.Writes {
			w := run.nodes[key]
			if w == nil {
				return ErrUnsupported
			}
			if w.task.Valid {
				// Input materialization runs before the script. A failure there
				// means no deployment was attempted. The worker durably creates
				// the script step before sending any command bytes.
				var sent bool
				if err = tx.QueryRowContext(ctx, "select exists(select 1 from task_steps where task_id=$1 and step_key='script')", w.task.String).Scan(&sent); err != nil {
					return err
				}
				wrote = wrote || w.status == "SUCCESS"
				unknown = unknown || sent && w.status != "SUCCESS"
			}
		}
		check := ""
		if node := run.nodes[f.Verification]; node != nil && node.task.Valid && (node.kind == "CHECK" || node.kind == "SHELL") {
			check = node.status
		}
		result, e := f.Complete(ctx, tx, run.id, now, wrote, unknown, state.Status, check)
		if e != nil {
			return e
		}
		if err = run.audit(ctx, tx, now, "", "deployment.finish", object{"key": f.Key, "wrote": wrote, "unknown": unknown, "status": state.Status, "verification": result.Verification, "verificationNodeId": result.VerificationNode, "previousVerified": result.PreviousVerified, "restores": result.Restores}); err != nil {
			return err
		}
	}
	if state.Status == "SUCCESS" {
		return run.queueServiceDiscovery(ctx, tx, now)
	}
	return nil
}

// A native run is bound to one execution server. Only a successful shell
// delivery on that server counts, even when multiple nodes used the service.
// The sampler performs all SSH access after this transaction commits.
func (run *execution) queueServiceDiscovery(ctx context.Context, tx *sql.Tx, now int64) error {
	cmds := run.route.commands
	if cmds == nil || cmds.Workspace.ServiceID == "" || !run.host.Valid || cmds.Target.ID != run.host.String {
		return nil
	}
	w, host := cmds.Workspace, cmds.Target
	_, err := tx.ExecContext(ctx, `insert into service_runtime_discovery(service_id,server_id,revision,attempts,next_at,suppressed)
 select s.id,h.id,1,0,$1,0 from services s join projects p on p.id=s.project_id
 join servers h on h.id=$2
 where s.id=$3 and p.id=$4 and s.runtime_name=$5 and s.archived_at is null and p.deleted_at is null
 and h.is_active=1 and h.host=$6 and h.port=$7 and h.host_key_fingerprint=$8
 and exists(select 1 from execution_node_runs n join tasks t on t.id=n.task_id
   join task_targets tt on tt.task_id=t.id
   where n.run_id=$9 and n.node_type='SHELL' and n.status='SUCCESS'
   and t.task_type='GRAPH_MODULE' and t.status='SUCCESS' and t.project_id=p.id and t.service_id=s.id
   and tt.status='SUCCESS' and tt.server_id=h.id)
 on conflict(service_id,server_id) do update set revision=service_runtime_discovery.revision+1,
 attempts=0,next_at=excluded.next_at,last_error=null where service_runtime_discovery.suppressed=0`,
		now, host.ID, w.ServiceID, run.project, w.Variables["VEYOPS_SERVICE_RUNTIME_NAME"], host.Host, host.Port, host.HostKeyFingerprint, run.id)
	return err
}

func (run *execution) join(n *nodeRun) flowjoin.Decision {
	plan := run.route
	incoming := plan.Incoming[n.key]
	if n.kind != "START" && len(incoming) == 0 {
		return flowjoin.Decision{State: "excluded"}
	}
	parents := make([]flowjoin.Parent, 0, len(incoming))
	for _, i := range incoming {
		e := plan.edges[i]
		parents = append(parents, flowjoin.Parent{ID: e.From, Status: run.nodes[e.From].status, When: e.When, Match: plan.matches[e.From], Continue: obj(plan.nodes[e.From]["shell"])["continueOnFailure"] == true})
	}
	return flowjoin.Evaluate(parents)
}

func (run *execution) step(ctx context.Context, tx *sql.Tx, n *nodeRun, now int64) error {
	plan := run.route
	def := plan.nodes[n.key]
	at := millis(now)
	if n.task.Valid {
		if n.kind == "RESOURCE_ACTION" {
			return run.resourceStep(ctx, tx, n, nil, nil, now)
		}
		return run.observeCommand(ctx, tx, n, now)
	}
	if n.status == "WAITING" && plan.steps[n.key].Editor == "OPERATION" {
		return run.resourceStep(ctx, tx, n, nil, nil, now)
	}
	if n.child.Valid {
		return run.observeChild(ctx, tx, n, now)
	}
	if run.status == "CANCEL_REQUESTED" {
		if n.status == "WAITING" && (n.kind == "CONFIRM" || n.kind == "ITERATE") {
			out, err := n.waitingOutput()
			if err != nil {
				return err
			}
			state := "CANCELLED"
			if run.timedOut {
				state = "TIMED_OUT"
			}
			out["stopReason"] = state
			return n.write(ctx, tx, state, "整链已停止，保留等待记录。", out, n.started, at, nil)
		}
		if n.kind == "END" && run.workspace.Valid && !run.moduleStop {
			return run.interruptedWorkspace(ctx, tx, n, now)
		}
		if run.timedOut && (n.status == "WAITING" || n.waitingForTarget || run.join(n).State == "ready") {
			return n.write(ctx, tx, "TIMED_OUT", "整链执行已超时，未启动后续动作。", nil, n.started, at, nil)
		}
		state := "SKIPPED"
		if n.status == "WAITING" {
			state = "CANCELLED"
		}
		return n.write(ctx, tx, state, "执行流已请求取消。", nil, n.started, at, nil)
	}
	gate := run.join(n)
	if n.kind == "END" && run.route.commands != nil && run.workspace.Valid {
		return run.completeWorkspace(ctx, tx, n, now, gate.State)
	}
	switch gate.State {
	case "excluded":
		return n.write(ctx, tx, "SKIPPED", "条件分支未被选中。", nil, n.started, at, nil)
	case "wait":
		return nil
	case "skip":
		return n.write(ctx, tx, "SKIPPED", "上游节点「"+run.nodes[gate.Parent].name+"」未成功。", nil, n.started, at, nil)
	}
	var log string
	var out object
	var evidence *string
	step := plan.steps[n.key]
	values, reads, valid := run.readFields(def)
	if !valid {
		return n.write(ctx, tx, "FAILED", "运行时输入缺测、失效或不符合声明。", object{"_reads": reads}, at, at, nil)
	}
	switch step.Handler {
	case "CONFIRM":
		return run.waitConfirmation(ctx, tx, n, def, now)
	case "ITERATE":
		return run.iterate(ctx, tx, n, def, now)
	case "RESOURCE":
		return run.resourceStep(ctx, tx, n, values, reads, now)
	case "PURE":
		args := maps.Clone(values)
		maps.Copy(args, obj(def["settings"]))
		if flowsteps.Check(step.Inputs, args, true) != "" {
			return n.write(ctx, tx, "FAILED", "运行时参数类型错误。", nil, at, at, nil)
		}
		result, err := step.Pure(args)
		if err != nil || flowsteps.Check(step.Outputs, result, true) != "" {
			return n.write(ctx, tx, "FAILED", "步骤未返回约定的结果。", nil, at, at, nil)
		}
		for _, v := range result {
			if s, ok := v.(string); ok && (privateValue.MatchString(s) || flowsteps.Sensitive(s)) {
				return n.write(ctx, tx, "FAILED", "输出包含敏感内容。", nil, at, at, nil)
			}
		}
		out = result
		log = step.Label + "已完成。"
	case "REMOTE":
		return run.enqueueCommand(ctx, tx, n, now, false)
	case "START":
		log = "执行流已开始"
	case "LOG":
		log = text(def["message"]) + inputSummary(values)
	case "PARALLEL":
		log = "并行分支就绪。"
	case "JOIN":
		log = "已选中的分支全部完成。"
	case "CONDITION", "SWITCH":
		match := plan.matches[n.key]
		if plan.pending[n.key] {
			match = judge(def, obj(reads["value"]))
			if match == "" {
				return n.write(ctx, tx, "FAILED", "当前数据质量没有匹配的出口。", object{"_reads": reads}, at, at, nil)
			}
			if err := plan.choose(n.key, match); err != nil {
				return err
			}
		}
		if match == "" {
			return n.write(ctx, tx, "FAILED", "判断节点缺少所选分支的输入。", nil, at, at, nil)
		}
		log, out = branchResult(def, match)
	case "DELAY", "APPROVAL", "SOURCE_REVIEW":
		started := n.started
		if !started.Valid {
			started = at
		}
		if n.kind == "DELAY" {
			wake := started.Int64 + 1000*seconds(def["delaySeconds"], 86400)
			out = object{"wakeAt": wake}
			if wake <= now {
				return n.write(ctx, tx, "SUCCESS", "延时已完成。", out, started, at, nil)
			}
			log = "等待延时结束。"
		} else {
			expires := deadline(def, started.Int64)
			if expires <= now {
				return run.expire(ctx, tx, n, expires, now)
			}
			out = object{"expiresAt": expires}
			log = "等待管理员审批。"
			if n.kind == "SOURCE_REVIEW" && n.status != "WAITING" {
				scope, hash, err := run.sourceReviewScope(n.key)
				if err != nil {
					return n.write(ctx, tx, "FAILED", "源码审核缺少已确认的实际提交。", nil, started, at, nil)
				}
				out["scope"], out["scopeHash"] = scope, hash
				log = "等待管理员审核实际源码。"
			}
		}
		if n.status == "WAITING" {
			return nil
		}
		return n.write(ctx, tx, "WAITING", log, out, started, sql.NullInt64{}, nil)
	case "END":
		if plan.commands != nil && plan.commands.captures() {
			return n.write(ctx, tx, "FAILED", "登记产物需要已完成的工作区动作。", nil, at, at, nil)
		}
		if run.platform {
			log = "平台执行链已结束。"
			out = object{}
		} else if plan.simple {
			log = "执行流已核对交付结果。"
			out = object{"artifactIds": []string{}, "sources": []string{}}
		} else {
			log = "执行流已结束"
			out = object{}
			fields := `{"outputFields":[]}`
			evidence = &fields
		}
	default:
		return ErrUnsupported
	}
	if len(reads) > 0 {
		if out == nil {
			out = object{}
		}
		if n.kind == "END" {
			maps.Copy(out, values)
		}
		out["_reads"] = reads
	}
	return n.write(ctx, tx, "SUCCESS", log, out, at, at, evidence)
}

// Only the explicitly linked child from this project, graph and version
// can unblock the caller. Never create or replay a remote dispatch here.
func (run *execution) observeChild(ctx context.Context, tx *sql.Tx, n *nodeRun, now int64) error {
	var status string
	var started int64
	var finished sql.NullInt64
	err := tx.QueryRowContext(ctx, `select status,created_at,finished_at from execution_flow_runs
   where id=$1 and parent_run_id=$2 and project_id=$3 and graph_id=$4 and version=$5 and flow_id=$6 and deleted_at is null`,
		n.child.String, run.id, run.project, run.graph, run.version, run.route.nodes[n.key]["flowId"]).Scan(&status, &started, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnsupported
	}
	if err != nil {
		return err
	}
	if !terminal(status) {
		switch status {
		case "QUEUED", "WAITING", "RUNNING", "CANCEL_REQUESTED":
			n.status = status
			return nil
		}
		return ErrUnsupported
	}
	var result string
	err = tx.QueryRowContext(ctx, `select output_json from execution_node_runs where run_id=$1 and node_type='END'
  and output_json is not null order by position limit 1`, n.child.String).Scan(&result)
	output := object{}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && (json.Unmarshal([]byte(result), &output) != nil || output == nil) {
		return ErrUnsupported
	}
	output["childRunId"] = n.child.String
	log := "子执行流未成功，详情见子运行。"
	if status == "SUCCESS" {
		log = "子执行流已完成。"
	}
	if !finished.Valid {
		finished = millis(now)
	}
	return n.write(ctx, tx, status, log, output, millis(started), finished, nil)
}
