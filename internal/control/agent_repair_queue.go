package control

import (
	"context"
	"database/sql"
	"errors"
)

func (r *agentRepair) payload() object {
	return object{"steps": r.steps, "targets": []sshTarget{r.target}, "strategy": "SEQUENTIAL", "maxParallel": 1, "timeout": 900, "failurePolicy": "STOP",
		"aiRepair": object{"kind": repairKind, "taskId": r.source, "proposalId": r.proposal, "automatic": r.automatic}}
}

// The queue, incident and proposal must commit together. A duplicate approval
// can only read back the original task, even if its first response was lost.
func (r *agentRepair) enqueue(q *request) (string, error) {
	if r.actor != q.user.ID || r.role != q.user.Role {
		return "", reject(403, "修复提案归属已变化")
	}
	id, err := q.enqueueOperation(operationSubmission{kind: "OPERATION_PLAN", name: r.name, project: r.scope.project, service: r.scope.service, environment: r.scope.environment,
		confirmation: "ai-repair:" + r.source, version: r.version, payload: r.payload(), targets: []sshTarget{r.target}})
	if err != nil {
		return "", err
	}
	stamp := now()
	var linked string
	err = q.row(`update ai_action_proposals set status='APPROVED',confirmed_by=?,confirmed_at=?,task_id=?
		where id=? and status='PENDING' and action_type='initialize_component' and created_by=? and conversation_id is null
		and expires_at>? and task_id is null and policy_snapshot_json=? and payload_json=? and preview_json=? returning id`,
		r.actor, stamp, id, r.proposal, r.actor, stamp, r.grant, encode(r.prepared), encode(r.preview)).Scan(&linked)
	if errors.Is(err, sql.ErrNoRows) {
		return "", reject(409, "修复提案已失效或授权已变化")
	}
	if err != nil {
		return "", err
	}
	err = q.row(`update ai_failure_incidents set status='REPAIRING',repair_task_id=?,updated_at=?
		where task_id=? and proposal_id=? and status='AWAITING_APPROVAL' and repair_task_id is null returning task_id`,
		id, stamp, r.source, r.proposal).Scan(&linked)
	if errors.Is(err, sql.ErrNoRows) {
		return "", reject(409, "故障已处理或授权已变化")
	}
	if err != nil {
		return "", err
	}
	if err = q.audit("ai.proposal.confirm", "ai_proposal", r.proposal, object{"taskId": id, "automatic": r.automatic}); err != nil {
		return "", err
	}
	return id, q.audit("ai.failure.repair", "task", r.source, object{"repairTaskId": id, "automatic": r.automatic, "component": r.component})
}

func (q *request) confirmAgentRepair(row object) (any, error) {
	proposal := field(row, "id")
	var source, grant string
	var existing sql.NullString
	err := q.row(`select i.task_id,p.policy_snapshot_json,i.repair_task_id from ai_failure_incidents i join ai_action_proposals p on p.id=i.proposal_id
		join tasks s on s.id=i.task_id and s.created_by=p.created_by
		where p.id=? and p.created_by=? and p.action_type='initialize_component' and p.conversation_id is null and p.policy_snapshot_json is not null`,
		proposal, q.user.ID).Scan(&source, &grant, &existing)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(409, "此提案没有可验证的故障绑定")
	}
	if err != nil {
		return nil, err
	}
	snapshot, err := parseObject(grant)
	if err != nil || snapshot["kind"] != repairKind {
		return nil, reject(409, "此提案没有可验证的修复计划")
	}
	scopes, err := q.proposalScopes()
	if err != nil {
		return nil, err
	}
	if err = presentAgentProposal(row, scopes, q.user.Role, false); err != nil {
		return nil, err
	}
	if row["scopeRevoked"] == true {
		return nil, reject(403, "修复提案授权已失效")
	}
	task := field(row, "taskId")
	switch row["status"] {
	case "APPROVED":
		if !existing.Valid || existing.String != task {
			return nil, reject(409, "故障修复回执不完整")
		}
	case "PENDING":
		if existing.Valid || row["expiresAt"].(int64) <= now() {
			return nil, reject(409, "修复提案已处理或已过期")
		}
		r, err := q.repairCandidate(source, proposal, "AWAITING_APPROVAL")
		if err != nil {
			return nil, err
		}
		if r == nil || r.automatic || r.grant != grant {
			return nil, reject(409, "修复授权、原任务、目标或内置方案已变化")
		}
		task, err = r.enqueue(q)
		if err != nil {
			return nil, err
		}
		row["status"], row["taskId"] = "APPROVED", task
	default:
		return nil, reject(409, "此提案已处理")
	}
	receipt, err := q.operationResult(task)
	if err != nil {
		return nil, err
	}
	return object{"proposal": row, "task": receipt}, nil
}

// Called after acquiring the worker lease and before every remote step. A
// policy downgrade, key rotation or stale plan invalidates even a queued task.
func (a *API) CheckAgentRepair(ctx context.Context, tx *sql.Tx, id string, raw []byte) error {
	q := a.recoveryRequest(ctx)
	q.tx = tx
	var source, proposal string
	err := q.row(`select i.task_id,i.proposal_id from ai_failure_incidents i join tasks t on t.id=i.repair_task_id
		where t.id=? and t.status='RUNNING' and t.attempt_count=1 and i.status='REPAIRING'`, id).Scan(&source, &proposal)
	if err != nil {
		return err
	}
	return q.verifyRepairBindings(id, source, proposal, string(raw))
}

func (q *request) verifyRepairBindings(id, source, proposal, raw string) error {
	r, err := q.repairCandidate(source, proposal, "REPAIRING")
	if err != nil {
		return err
	}
	if r == nil || raw != encode(r.payload()) {
		return reject(409, "修复任务或授权已变化")
	}
	var valid bool
	err = q.row(`select exists(select 1 from tasks t join ai_action_proposals p on p.task_id=t.id
		join ai_failure_incidents i on i.proposal_id=p.id and i.repair_task_id=t.id and i.task_id=?
		where t.id=? and t.created_by=? and t.deleted_at is null and t.task_type='OPERATION_PLAN' and t.origin='USER'
		and t.project_id=? and t.service_id=? and t.environment_id=? and t.operation_plan_version_id=? and t.payload_json=? and t.idempotency_key=?
		and p.id=? and p.status='APPROVED' and p.action_type='initialize_component' and p.conversation_id is null
		and p.created_by=t.created_by and p.confirmed_by=p.created_by and p.confirmed_at<p.expires_at
		and p.policy_snapshot_json=? and p.payload_json=? and p.preview_json=?
		and (select count(*) from task_targets where task_id=t.id)=1
		and exists(select 1 from task_targets where task_id=t.id and server_id=?))`,
		r.source, id, r.actor, r.scope.project, r.scope.service, r.scope.environment, r.version, raw, "ai-repair:"+source,
		proposal, r.grant, encode(r.prepared), encode(r.preview), r.target.ID).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return reject(409, "修复审批或任务回执不完整")
	}
	return nil
}

// A count alone would accept a substituted step or a receipt from another
// target. Verify the exact sequence signed off in the original proposal.
func (q *request) repairReceipts(row, payload object) (bool, error) {
	task := field(row, "repair_task_id")
	err := q.verifyRepairBindings(task, field(row, "task_id"), field(row, "proposal_id"), field(row, "payload_json"))
	if err != nil {
		var denial *problem
		if errors.As(err, &denial) {
			return false, nil
		}
		return false, err
	}
	steps := items(payload["steps"])
	rows, err := q.rows(`select s.step_order,s.step_key,s.status,s.exit_code,s.step_type,s.execution_target_key,
		x.server_id,x.status as target_status,x.exit_code as target_exit from task_steps s
		left join task_targets x on x.id=s.task_target_id and x.task_id=s.task_id where s.task_id=? order by s.step_order,s.id`, task)
	if err != nil || len(rows) != len(steps) {
		return false, err
	}
	for i, s := range rows {
		if s["step_order"] != int64(i) || s["step_key"] != at(steps[i], "key") || s["status"] != "SUCCESS" || s["exit_code"] != int64(0) ||
			s["step_type"] != "SSH_COMMAND" || s["execution_target_key"] != s["server_id"] || s["target_status"] != "SUCCESS" || s["target_exit"] != int64(0) {
			return false, nil
		}
	}
	return true, nil
}
