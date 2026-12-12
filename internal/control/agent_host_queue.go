package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

func (p *agentTaskPlan) enqueue(q *request, id, snapshot string) (object, error) {
	if p.prepared["action"] == "execute_command" {
		args := obj(p.prepared["payload"])
		input := object{"name": args["name"], "command": args["command"], "serverIds": args["serverIds"], "confirmed": true,
			"expectedTargetHash": p.prepared["bindingsHash"], "confirmationId": selectionHash([]string{commandProposalKind, id, snapshot}),
			"strategy": "PARALLEL", "failurePolicy": "CONTINUE", "timeout": float64(300)}
		task, err := q.submitCommandInput(input)
		return obj(task), err
	}
	if err := p.probe(q, func(r *request) error { return p.pending(r, id, snapshot) }); err != nil {
		return nil, err
	}
	var task string
	var err error
	switch p.prepared["action"] {
	case agentImageTool:
		result, err := q.submitImageBatch(p.batch, p.registry, q.agentProbe.review)
		if err != nil {
			return nil, err
		}
		tasks, ok := result["tasks"].([]object)
		if !ok || len(tasks) != 1 {
			return nil, reject(409, "无法核验镜像任务")
		}
		task = field(tasks[0], "id")
	case agentComponentTool:
		if _, err = q.checkedImageTargets(p.hosts, true); err != nil {
			return nil, err
		}
		plan := p.component
		task, err = q.enqueueOperation(operationSubmission{kind: "OPERATION_PLAN", name: plan.name, version: plan.version, targets: p.hosts,
			payload: object{"steps": plan.steps, "strategy": "PARALLEL", "maxParallel": 2, "failurePolicy": "CONTINUE", "timeout": 900}})
		if err != nil {
			return nil, err
		}
		if err = q.audit("operation_plan.run", "task", task, object{"planId": failurePlans[plan.component], "version": 1, "targetCount": len(p.hosts)}); err != nil {
			return nil, err
		}
	default:
		return nil, reject(403, "无法确认此操作")
	}
	// Seal the actual worker input, including the server-side execution
	// defaults, in the same transaction as the proposal and the queue row.
	var raw string
	if err = q.row("select payload_json from tasks where id=?", task).Scan(&raw); err != nil {
		return nil, err
	}
	key := agentTaskKey(task, id, snapshot, raw)
	if err = q.row("update tasks set idempotency_key=? where id=? and idempotency_key is null returning id", key, task).Scan(&task); err != nil {
		return nil, err
	}
	return q.operationResult(task)
}

func agentTaskKey(task, id, snapshot, raw string) string {
	return "ai-action:" + selectionHash([]string{task, id, snapshot, raw})
}

// The queue calls this after admission and again before every remote effect.
// Re-resolve all authorizations without using the provider or re-probing SSH.
func (a *API) CheckAgentAction(ctx context.Context, tx *sql.Tx, task string, raw []byte) error {
	q := a.recoveryRequest(ctx)
	q.tx = tx
	var id, conversation, tool, body, preview, snapshot, key, resources, kind, version string
	err := q.row(`select p.id,p.conversation_id,p.action_type,p.payload_json,p.preview_json,p.policy_snapshot_json,
		t.idempotency_key,c.resources_json,t.task_type,coalesce(t.operation_plan_version_id,''),u.id,u.role
		from tasks t join ai_action_proposals p on p.task_id=t.id and p.created_by=t.created_by
		join ai_conversations c on c.id=p.conversation_id and c.user_id=p.created_by
		join users u on u.id=t.created_by and u.status='ACTIVE' and u.must_change_password=0 and u.role in ('ADMIN','OPERATOR')
		where t.id=? and t.status='RUNNING' and t.origin='USER' and t.deleted_at is null and t.payload_json=?
		and p.status='APPROVED' and p.confirmed_by=p.created_by and p.confirmed_at<p.expires_at and p.risk_level='HIGH'`,
		task, string(raw)).Scan(&id, &conversation, &tool, &body, &preview, &snapshot, &key, &resources, &kind, &version, &q.user.ID, &q.user.Role)
	if err != nil {
		return err
	}
	invalid := reject(409, "任务内容或提案授权已变化")
	if key != agentTaskKey(task, id, snapshot, string(raw)) || !slices.Contains([]string{agentComponentTool, agentImageTool}, tool) {
		return invalid
	}
	c, err := q.ownedConversation(conversation)
	if err != nil {
		return err
	}
	scopes, err := q.proposalScopes()
	if err != nil {
		return err
	}
	access, err := q.historyGrants(c.page, c.project)
	if err != nil {
		return err
	}
	var refs []object
	if json.Unmarshal([]byte(resources), &refs) != nil {
		return invalid
	}
	for _, ref := range refs {
		if err = q.checkChatResource(c, ref); err != nil {
			return err
		}
	}
	stored, err := parseObject(body)
	if err != nil {
		return invalid
	}
	plan, err := q.prepareAgentTask(conversation, c, scopes, tool, obj(stored["payload"]))
	if err != nil {
		return err
	}
	if tool == agentImageTool {
		if kind != "IMAGE_OPERATION" || version != "" {
			return invalid
		}
		plan.prepared["inspection"] = stored["inspection"]
	} else if kind != "OPERATION_PLAN" || version != plan.component.version {
		return invalid
	}
	if body != encode(plan.prepared) || preview != encode(plan.preview) || snapshot != commandGrant(id, c, access.key, resources, plan.prepared, plan.preview) {
		return invalid
	}
	rows, err := q.rows("select server_id from task_targets where task_id=? order by server_id", task)
	if err != nil {
		return err
	}
	if len(rows) != len(plan.hosts) {
		return invalid
	}
	for i, h := range plan.hosts {
		if rows[i]["server_id"] != h.ID {
			return invalid
		}
	}
	return nil
}
