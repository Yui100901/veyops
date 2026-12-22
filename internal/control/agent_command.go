package control

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const commandProposalKind = "go-command-v1"

var privateCommandText = regexp.MustCompile(`(?i)(?:-----BEGIN (?:[A-Z]+ )*PRIVATE KEY-----|\bbearer[ \t]+\S+|\b(?:token|passwd|password|secret|api[_-]?key)\b["']?[ \t]*(?:[=:]|[ \t])[ \t]*\S+)`)

func (q *request) noPendingReview(conversation string) error {
	if _, err := q.exec("update ai_action_proposals set status='EXPIRED' where conversation_id=? and created_by=? and status='PENDING' and expires_at<=?", conversation, q.user.ID, now()); err != nil {
		return err
	}
	var pending bool
	if err := q.row("select exists(select 1 from ai_action_proposals where conversation_id=? and created_by=? and status='PENDING')", conversation, q.user.ID).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return reject(409, "此会话已有待审核提案，请先确认或拒绝")
	}
	return nil
}

func (turn *chatTurn) proposeAgentTask(q *request, id, tool string, args object) (any, error) {
	return q.write(operator, false, func(q *request) (any, error) {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		if err := turn.check(q); err != nil {
			return nil, err
		}
		if err := q.noPendingProposal(turn.scope.Conversation); err != nil {
			return nil, err
		}
		scopes, err := q.proposalScopes()
		if err != nil {
			return nil, err
		}
		c := ownedConversation{project: turn.project, page: turn.page, mode: turn.scope.Mode}
		plan, err := q.prepareAgentTask(turn.scope.Conversation, c, scopes, tool, args)
		if err != nil {
			return nil, err
		}
		if tool == agentImageTool {
			if err := plan.probe(q, turn.check); err != nil {
				return nil, err
			}
		}
		prepared, preview := plan.prepared, plan.preview
		at := now()
		until := at + (15 * time.Minute).Milliseconds()
		snapshot := commandGrant(id, c, turn.scope.Access, turn.scope.Resources, prepared, preview)
		_, err = q.exec(`insert into ai_action_proposals(id,created_by,conversation_id,action_type,payload_json,preview_json,risk_level,policy_snapshot_json,status,expires_at,created_at)
            values(?,?,?,?,?,?,?,?,'PENDING',?,?)`, id, q.user.ID, turn.scope.Conversation, tool, encode(prepared), encode(preview), plan.risk, snapshot, until, at)
		if err != nil {
			return nil, err
		}
		if err = q.audit("ai.proposal.create", "ai_proposal", id, object{"action": tool, "targetCount": preview["targetCount"]}); err != nil {
			return nil, err
		}
		turn.proposal = object{"id": id, "actionType": tool, "payload": prepared["payload"], "preview": preview, "riskLevel": plan.risk, "status": "PENDING", "expiresAt": until, "createdAt": at, "conversationId": turn.scope.Conversation}
		return object{"status": "PENDING_CONFIRMATION", "proposalId": id, "expiresAt": until}, nil
	})
}

// Approval binds the displayed command to the exact session, policy and live SSH
// snapshot. Neither a tool call nor text supplied by a model can approve a task.
func commandGrant(id string, c ownedConversation, access, resources string, prepared, preview object) string {
	return encode(object{"kind": commandProposalKind, "digest": selectionHash([]any{id, access, c.mode, c.page, c.project, resources, prepared, preview})})
}

func (q *request) prepareAgentCommand(conversation string, c ownedConversation, scopes map[string]proposalScope, args object) (object, object, error) {
	invalid := reject(400, "命令或服务器选择无效")
	if !slices.Contains([]string{"CONFIRM", "FULL_CONTROL"}, c.mode) || c.page != nil && c.page["kind"] != "COMMAND_TARGETS" {
		return nil, nil, reject(403, "此会话不允许创建命令提案")
	}
	cmd, name := field(args, "command"), field(args, "name")
	if !known(args, "serverIds", "command", "name") || strings.TrimSpace(cmd) == "" || !validText(cmd, 1, 65536) || args["name"] != nil && !validText(name, 1, 120) || strings.ContainsRune(cmd+name, 0) {
		return nil, nil, invalid
	}
	for _, s := range []string{cmd, name} {
		if redactModelText(s, "") != s || secretAssignment.MatchString(s) || privateCommandText.MatchString(s) {
			return nil, nil, reject(400, "请勿在 AI 命令中填写明文凭据")
		}
	}
	if name == "" {
		name = "AI 命令"
	}
	raw := items(args["serverIds"])
	if len(raw) == 0 || len(raw) > 100 {
		return nil, nil, invalid
	}
	ids := make([]string, 0, len(raw))
	for _, v := range raw {
		id, _ := v.(string)
		id = strings.ToLower(id)
		if !agentPolicyID(id) || slices.Contains(ids, id) {
			return nil, nil, invalid
		}
		if c.page != nil && !slices.Contains(items(c.page["serverIds"]), any(id)) {
			return nil, nil, reject(403, "提案超出当前页面选择的服务器范围")
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	allowed, err := proposalVisible(preparedProposal{Action: "execute_command", ServerIDs: ids, ProjectID: c.project}, scopes, q.user.Role, c.mode, true)
	if err != nil {
		return nil, nil, err
	}
	if !allowed {
		return nil, nil, reject(403, "当前策略不允许该命令或目标")
	}
	hosts, _, err := q.resolveCommandSelection(selectedHosts{ServerIDs: ids})
	if err != nil {
		return nil, nil, err
	}
	if err = q.checkOperationTargets(hosts); err != nil {
		return nil, nil, err
	}
	if len(hosts) != len(ids) {
		return nil, nil, reject(409, "提案服务器已变化")
	}
	targets, err := targetPreview(hosts, nil)
	if err != nil {
		return nil, nil, err
	}
	prepared := object{"action": "execute_command", "conversationId": conversation, "projectId": nullText(c.project), "serverIds": ids, "bindingsHash": targets["targetHash"],
		"payload": object{"name": name, "command": cmd, "serverIds": ids}}
	preview := object{"command": cmd, "targets": targets["targets"], "targetCount": len(hosts)}
	return prepared, preview, nil
}

// The queue row, approval CAS, receipt and audit share one transaction. In
// particular, a rejected/expired proposal cannot leave behind a runnable task.
func (q *request) confirmAgentProposalTx(in *graphStart) (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	if _, err = q.body(); err != nil {
		return nil, err
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	rows, err := q.rows(proposalViewQuery+"p.id=? and p.created_by=?", id, q.user.ID)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, reject(404, "操作提案不存在")
	}
	row := rows[0]
	if !q.api.Plan.AllowsTool(field(row, "actionType")) {
		return nil, reject(403, "此提案的执行模块已停用")
	}
	conversation := field(row, "conversationId")
	if sourceWrite(field(row, "actionType")) {
		return q.confirmSourceTx(row)
	}
	if row["actionType"] == agentFlowTool && conversation != "" {
		return q.confirmAgentFlow(row, in)
	}
	if row["actionType"] == "initialize_component" && conversation == "" {
		return q.confirmAgentRepair(row)
	}
	tool := field(row, "actionType")
	if !slices.Contains([]string{"execute_command", agentImageTool, agentComponentTool}, tool) || conversation == "" {
		return nil, reject(409, "此提案无法由当前版本确认，请重新生成提案")
	}
	scopes, err := q.proposalScopes()
	if err != nil {
		return nil, err
	}
	c, err := q.ownedConversation(conversation)
	if err != nil {
		return nil, err
	}
	stored, err := parseObject(row["payload_json"])
	if err != nil {
		return nil, err
	}
	var snapshot, resources string
	if err = q.row(`select coalesce(p.policy_snapshot_json,''),c.resources_json from ai_action_proposals p join ai_conversations c on c.id=p.conversation_id and c.user_id=p.created_by where p.id=? and p.created_by=?`, id, q.user.ID).Scan(&snapshot, &resources); err != nil {
		return nil, err
	}
	var grant struct{ Kind string }
	if json.Unmarshal([]byte(snapshot), &grant) != nil || grant.Kind != commandProposalKind || stored["conversationId"] != conversation || field(stored, "projectId") != c.project {
		return nil, reject(409, "此提案未绑定当前会话或任务，请重新生成")
	}
	preview := field(row, "preview_json")
	if err = presentAgentProposal(row, scopes, q.user.Role, true); err != nil {
		return nil, err
	}
	if row["scopeRevoked"] == true {
		return nil, reject(403, "提案授权已失效")
	}
	switch row["status"] {
	case "APPROVED":
		// A retry can only rediscover the original task, never dispatch again.
		task, err := q.operationResult(field(row, "taskId"))
		if err != nil {
			return nil, err
		}
		return object{"proposal": row, "task": task}, nil
	case "PENDING":
		if row["expiresAt"].(int64) <= now() {
			return nil, reject(409, "操作提案已过期，请重新生成")
		}
	default:
		return nil, reject(409, "此提案已处理")
	}
	var refs []object
	if err = json.Unmarshal([]byte(resources), &refs); err != nil {
		return nil, err
	}
	for _, ref := range refs {
		if err = q.checkChatResource(c, ref); err != nil {
			return nil, err
		}
	}
	access, err := q.historyGrants(c.page, c.project)
	if err != nil {
		return nil, err
	}
	args := obj(stored["payload"])
	plan, err := q.prepareAgentTask(conversation, c, scopes, tool, args)
	if err != nil {
		return nil, err
	}
	if tool == agentImageTool {
		plan.prepared["inspection"] = stored["inspection"]
	}
	if row["riskLevel"] != plan.risk || encode(plan.preview) != preview || encode(plan.prepared) != encode(stored) || commandGrant(id, c, access.key, resources, plan.prepared, plan.preview) != snapshot {
		return nil, reject(409, "会话权限、提案内容或服务器配置已变化，请重新生成提案")
	}
	task, err := plan.enqueue(q, id, snapshot)
	if err != nil {
		return nil, err
	}
	at := now()
	res, err := q.exec("update ai_action_proposals set status='APPROVED',confirmed_at=?,confirmed_by=?,task_id=? where id=? and created_by=? and conversation_id=? and status='PENDING' and expires_at>?", at, q.user.ID, task["id"], id, q.user.ID, conversation, at)
	if err != nil {
		return nil, err
	}
	if n, e := res.RowsAffected(); e != nil || n != 1 {
		return nil, reject(409, "提案已处理或过期")
	}
	if err = q.audit("ai.proposal.confirm", "ai_proposal", id, object{"taskId": task["id"], "automatic": false}); err != nil {
		return nil, err
	}
	text := encode(object{"status": "TASK_CREATED", "taskId": task["id"], "taskStatus": task["status"]})
	meta := encode(object{"Kind": "tool-turn-v1", "Mode": c.mode})
	if err = q.addChatMessage(uuid.NewString(), conversation, "TOOL", object{"text": text, "name": tool, "accessKey": access.key}, meta); err != nil {
		return nil, err
	}
	row["status"], row["taskId"] = "APPROVED", task["id"]
	return object{"proposal": row, "task": task}, nil
}
