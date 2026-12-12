package control

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
)

// Approval is consumed before a remote write. When a provider loses its
// response, a subsequent POST can recover a receipt but cannot write again.
type sourceDispatch struct {
	id, actor, conversation, grant, access string
	prepared                               object
	automatic                              *chatTurn
}

func sourceWrite(name string) bool {
	return name == "publish_source_branch" || name == "open_pull_request"
}

func (q *request) sourceScope(c ownedConversation, scopes map[string]proposalScope, name string, args object) (bool, error) {
	project, repo := field(args, "projectId"), field(args, "repositoryId")
	denied := reject(403, "仓库或操作不在当前会话授权范围内")
	if q.user.Role == "VIEWER" || (c.page != nil && c.page["kind"] != "REPOSITORY") || project == systemProject || !agentPolicyID(project) || !agentPolicyID(repo) || (c.project != "" && c.project != project) || (c.page["repositoryId"] != nil && c.page["repositoryId"] != repo) || (field(c.page, "commitSha") != "" && c.page["commitSha"] != args["baseCommit"]) {
		return false, denied
	}
	if err := checkToolScope(scopes, name, project, nil, []string{repo}); err != nil {
		return false, err
	}
	var exists bool
	if err := q.row("select exists(select 1 from repositories r join projects p on p.id=r.project_id where p.id=? and r.id=? and r.archived_at is null and p.deleted_at is null)", project, repo).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, denied
	}
	if name == "draft_source_change" {
		return false, nil
	}
	if !sourceWrite(name) || !slices.Contains([]string{"CONFIRM", "FULL_CONTROL"}, c.mode) {
		return false, denied
	}
	visible, err := proposalVisible(preparedProposal{Action: name, ProjectID: project, RepositoryID: repo}, scopes, q.user.Role, c.mode, true)
	if err != nil || !visible {
		return false, denied
	}
	// An unrestricted scope is never an explicit repository grant.
	auto, explicit := c.mode == "FULL_CONTROL", false
	for _, key := range []string{"", project} {
		scope, ok := scopes[key]
		if !ok {
			continue
		}
		if scope.mode != "FULL_CONTROL" || slices.Contains(scope.RequireConfirmActions, name) {
			auto = false
		}
		if slices.Contains(scope.RepositoryIDs, repo) {
			explicit = true
		}
		for _, rule := range scope.ActionRules {
			if rule.Action == name && rule.Effect == "CONFIRM" && (rule.Role == "" || rule.Role == q.user.Role) {
				auto = false
			}
		}
	}
	return auto && explicit, nil
}

func sourceGrant(id string, c ownedConversation, access, resources string, prepared object) string {
	return encode(object{"kind": "go-source-v1", "digest": selectionHash([]any{id, c.mode, c.project, c.page, access, resources, prepared})})
}

func (turn *chatTurn) proposeSource(q *request, id, action string, args object) (any, error) {
	var pending object
	value, err := q.write(operator, false, func(r *request) (any, error) {
		if err := r.graphLock(); err != nil {
			return nil, err
		}
		if err := turn.check(r); err != nil {
			return nil, err
		}
		if err := r.noPendingProposal(turn.scope.Conversation); err != nil {
			return nil, err
		}
		scopes, err := r.proposalScopes()
		if err != nil {
			return nil, err
		}
		c := ownedConversation{project: turn.project, page: turn.page, mode: turn.scope.Mode}
		automatic, err := r.sourceScope(c, scopes, action, args)
		if err != nil {
			return nil, err
		}
		prepared, err := r.prepareAgentSource(action, args)
		if err != nil {
			return nil, err
		}
		prepared["conversationId"] = turn.scope.Conversation
		grant := sourceGrant(id, c, turn.scope.Access, turn.scope.Resources, prepared)
		at := now()
		until := at + (15 * time.Minute).Milliseconds()
		_, err = r.exec("insert into ai_action_proposals(id,created_by,conversation_id,action_type,payload_json,preview_json,risk_level,policy_snapshot_json,status,expires_at,created_at) values(?,?,?,?,?,?,'UNKNOWN',?,'PENDING',?,?)", id, r.user.ID, turn.scope.Conversation, action, encode(prepared), encode(prepared["preview"]), grant, until, at)
		if err != nil {
			return nil, err
		}
		if err = r.audit("ai.proposal.create", "ai_proposal", id, object{"action": action, "repositoryId": prepared["repositoryId"]}); err != nil {
			return nil, err
		}
		if automatic {
			return r.consumeSource(id, turn.scope.Conversation, grant, turn.scope.Access, prepared, turn)
		}
		pending = object{"id": id, "actionType": action, "conversationId": turn.scope.Conversation, "payload": prepared["payload"], "preview": prepared["preview"], "riskLevel": "UNKNOWN", "status": "PENDING", "expiresAt": until, "createdAt": at}
		return object{"status": "PENDING_CONFIRMATION", "proposalId": id, "expiresAt": until}, nil
	})
	if err != nil {
		return nil, err
	}
	if work, ok := value.(*sourceDispatch); ok {
		result, err := work.execute(q)
		if err != nil {
			return nil, err
		}
		return object{"proposalId": id, "sourceChange": obj(result)["sourceChange"]}, nil
	}
	turn.proposal = pending
	return value, nil
}

func (q *request) consumeSource(id, conversation, grant, access string, prepared object, turn *chatTurn) (any, error) {
	at := now()
	res, err := q.exec("update ai_action_proposals set status='APPROVED',confirmed_by=?,confirmed_at=? where id=? and created_by=? and conversation_id=? and policy_snapshot_json=? and expires_at>? and status='PENDING'", q.user.ID, at, id, q.user.ID, conversation, grant, at)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return nil, reject(409, "提案已处理或过期")
	}
	if err = q.audit("ai.proposal.dispatch", "ai_proposal", id, object{"action": prepared["action"], "automatic": turn != nil}); err != nil {
		return nil, err
	}
	return &sourceDispatch{id, q.user.ID, conversation, grant, access, prepared, turn}, nil
}

func (q *request) verifySourceGrant(id, conversation string, stored object) (string, string, bool, error) {
	invalid := reject(409, "仓库、会话或提案绑定已变更，请重新生成")
	c, err := q.ownedConversation(conversation)
	if err != nil {
		return "", "", false, err
	}
	scopes, err := q.proposalScopes()
	if err != nil {
		return "", "", false, err
	}
	name := field(stored, "action")
	args := obj(stored["payload"])
	automatic, err := q.sourceScope(c, scopes, name, args)
	if err != nil {
		return "", "", false, err
	}
	var resources, grant string
	if err = q.row("select c.resources_json,coalesce(p.policy_snapshot_json,'') from ai_action_proposals p join ai_conversations c on c.id=p.conversation_id and c.user_id=p.created_by where p.id=? and p.created_by=? and p.conversation_id=? and p.action_type=?", id, q.user.ID, conversation, name).Scan(&resources, &grant); err != nil {
		return "", "", false, invalid
	}
	var refs []object
	if err = json.Unmarshal([]byte(resources), &refs); err != nil {
		return "", "", false, invalid
	}
	for _, ref := range refs {
		if err = q.checkChatResource(c, ref); err != nil {
			return "", "", false, err
		}
	}
	access, err := q.historyGrants(c.page, c.project)
	if err != nil {
		return "", "", false, err
	}
	fresh, err := q.prepareAgentSource(name, args)
	if err != nil {
		return "", "", false, err
	}
	fresh["conversationId"] = conversation
	if encode(fresh) != encode(stored) || sourceGrant(id, c, access.key, resources, fresh) != grant {
		return "", "", false, invalid
	}
	return grant, access.key, automatic, nil
}

func (q *request) confirmSourceTx(row object) (any, error) {
	id, conversation := field(row, "id"), field(row, "conversationId")
	stored, err := parseObject(row["payload_json"])
	if err != nil || conversation == "" || stored["conversationId"] != conversation || row["actionType"] != stored["action"] {
		return nil, reject(409, "提案未绑定当前会话")
	}
	preview, err := parseObject(row["preview_json"])
	if err != nil {
		return nil, err
	}
	if row["status"] == "APPROVED" {
		scopes, err := q.proposalScopes()
		if err != nil {
			return nil, err
		}
		c, err := q.ownedConversation(conversation)
		if err != nil {
			return nil, err
		}
		if _, err = q.sourceScope(c, scopes, field(stored, "action"), obj(stored["payload"])); err != nil {
			return nil, err
		}
		if err = presentAgentProposal(row, scopes, q.user.Role, true); err != nil {
			return nil, err
		}
		if row["scopeRevoked"] == true {
			return nil, reject(403, "提案权限已变更")
		}
		if preview["sourceChange"] == nil {
			return nil, reject(409, "已领取此操作，请核对远端分支或 PR 回执，不会重复提交")
		}
		return object{"proposal": row, "sourceChange": preview["sourceChange"]}, nil
	}
	if row["status"] != "PENDING" || encode(preview) != encode(stored["preview"]) {
		return nil, reject(409, "提案已处理或预览已变更")
	}
	grant, access, _, err := q.verifySourceGrant(id, conversation, stored)
	if err != nil {
		return nil, err
	}
	return q.consumeSource(id, conversation, grant, access, stored, nil)
}

func (work *sourceDispatch) check(q *request) error {
	if q.user.ID != work.actor {
		return reject(403, "操作人已变化")
	}
	if err := q.graphLock(); err != nil {
		return err
	}
	if work.automatic != nil {
		if err := work.automatic.check(q); err != nil {
			return err
		}
	}
	grant, access, auto, err := q.verifySourceGrant(work.id, work.conversation, work.prepared)
	if err != nil {
		return err
	}
	if grant != work.grant || access != work.access || work.automatic != nil && !auto {
		return reject(403, "代码评审操作的权限已变化")
	}
	var valid bool
	err = q.row("select exists(select 1 from ai_action_proposals where id=? and status='APPROVED' and confirmed_by=? and expires_at>? and payload_json=? and preview_json=?)", work.id, work.actor, now(), encode(work.prepared), encode(work.prepared["preview"])).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return reject(409, "评审分支或 PR 的授权已失效")
	}
	return nil
}

func (work *sourceDispatch) execute(q *request) (any, error) {
	guard := func() error {
		_, err := q.write(operator, false, func(r *request) (any, error) { return nil, work.check(r) })
		return err
	}
	if err := guard(); err != nil {
		return nil, err
	}
	result, err := q.executeAgentSource(work.prepared, guard)
	if err != nil || result["sourceChange"] == nil {
		// An interrupted provider response cannot distinguish failure from an
		// accepted push. The APPROVED marker is durable even if this audit fails.
		_ = q.audit("ai.proposal.execute_failed", "ai_proposal", work.id, object{"reconciliationRequired": true})
		if err != nil {
			return nil, err
		}
		return nil, reject(409, "请核对仓库回执")
	}
	return q.write(operator, false, func(r *request) (any, error) {
		if err := work.check(r); err != nil {
			return nil, err
		}
		id := work.id
		preview, _ := parseObject(encode(work.prepared["preview"]))
		preview["sourceChange"] = result["sourceChange"]
		res, err := r.exec("update ai_action_proposals set preview_json=? where id=? and created_by=? and status='APPROVED' and preview_json=?", encode(preview), id, work.actor, encode(work.prepared["preview"]))
		if err != nil {
			return nil, err
		}
		if n, e := res.RowsAffected(); e != nil || n != 1 {
			return nil, reject(409, "评审回执发生变化，请重新核对")
		}
		if err = r.audit("ai.proposal.confirm", "ai_proposal", id, object{"sourceChangeId": at(result, "sourceChange", "id"), "automatic": work.automatic != nil}); err != nil {
			return nil, err
		}
		if work.automatic == nil {
			c, err := r.ownedConversation(work.conversation)
			if err != nil {
				return nil, err
			}
			meta := encode(object{"Kind": "tool-turn-v1", "Mode": c.mode})
			if err = r.addChatMessage(uuid.NewString(), work.conversation, "TOOL", object{"text": encode(result["sourceChange"]), "name": work.prepared["action"], "accessKey": work.access}, meta); err != nil {
				return nil, err
			}
		}
		rows, err := r.rows(proposalViewQuery+"p.id=? and p.created_by=?", id, r.user.ID)
		if err != nil {
			return nil, err
		}
		if len(rows) != 1 {
			return nil, reject(409, "评审提案不存在")
		}
		return r.confirmSourceTx(rows[0])
	})
}

// Only the transaction that wins PENDING -> APPROVED may receive this
// in-process dispatch. The network call always runs after commit.
func (q *request) approveAgentAction() (any, error) {
	value, err := q.agentProposalTransaction(q.confirmAgentProposal)
	if err != nil {
		return nil, err
	}
	if work, ok := value.(*sourceDispatch); ok {
		return work.execute(q)
	}
	return value, nil
}
