package control

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/Yui100901/veyops/internal/rundecision"
	"github.com/go-chi/chi/v5"
)

type proposalScope struct {
	conversationScope
	AllowedActions, RequireConfirmActions []string
	ActionRules                           []struct {
		Action, Effect, Role, ServerID string
		MinimumTargets                 int
	}
	mode string
}

type preparedProposal struct {
	Action, ProjectID, RepositoryID, ConversationID, FailureTaskID string
	ServerIDs, SourceRepositoryIDs                                 []string
	Payload                                                        json.RawMessage
}

const proposalViewQuery = `select p.id,p.action_type as "actionType",p.risk_level as "riskLevel",p.status,p.expires_at as "expiresAt",
			p.task_id as "taskId",p.created_at as "createdAt",p.conversation_id as "conversationId",p.payload_json,p.preview_json,c.permission_mode
			from ai_action_proposals p left join ai_conversations c on c.id=p.conversation_id and c.user_id=p.created_by
			where `

func (q *request) listAgentProposals() (any, error) {
	id := chi.URLParam(q.Request, "id")
	if id != "" {
		if _, err := resourceParam(q, "id"); err != nil {
			return nil, err
		}
	}
	// Listing expires pending rows. Read actor, conversation and live grants in the same transaction.
	return q.write(signed, false, func(q *request) (any, error) {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		filter := "created_by=?"
		args := []any{q.user.ID}
		if id != "" {
			var owned bool
			if err := q.row("select exists(select 1 from ai_conversations where id=? and user_id=?)", id, q.user.ID).Scan(&owned); err != nil {
				return nil, err
			}
			if !owned {
				return nil, reject(404, "对话不存在")
			}
			filter += " and conversation_id=?"
			args = append(args, id)
		}
		if _, err := q.exec("update ai_action_proposals set status='EXPIRED' where "+filter+" and status='PENDING' and expires_at<=?", append(slices.Clone(args), now())...); err != nil {
			return nil, err
		}
		scopes, err := q.proposalScopes()
		if err != nil {
			return nil, err
		}
		query := proposalViewQuery + filter + " order by p.created_at desc,p.id"
		if id == "" {
			query += " limit 100"
		}
		rows, err := q.rows(query, args...)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if err := presentAgentProposal(row, scopes, q.user.Role, id != ""); err != nil {
				return nil, err
			}
		}
		return rows, nil
	})
}

func (q *request) proposalScopes() (map[string]proposalScope, error) {
	rows, err := q.rows("select project_id,mode,scope_json from ai_permission_policies")
	if err != nil {
		return nil, err
	}
	scopes := map[string]proposalScope{}
	for _, row := range rows {
		var s *proposalScope
		if err = json.Unmarshal([]byte(field(row, "scope_json")), &s); err != nil {
			return nil, err
		}
		if s == nil {
			return nil, errors.New("invalid proposal policy scope")
		}
		s.mode = field(row, "mode")
		if !slices.Contains(conversationModes, s.mode) {
			return nil, errors.New("invalid proposal policy mode")
		}
		scopes[field(row, "project_id")] = *s
	}
	return scopes, nil
}

func presentAgentProposal(row object, scopes map[string]proposalScope, role string, conversationList bool) error {
	var action preparedProposal
	if err := json.Unmarshal([]byte(field(row, "payload_json")), &action); err != nil {
		return err
	}
	mode := field(row, "permission_mode")
	bound := action.ConversationID != "" || conversationList
	linked := action.ConversationID == "" || action.ConversationID == field(row, "conversationId")
	allowed := linked && action.Action == row["actionType"] && (!bound || slices.Contains(conversationModes, mode))
	if allowed {
		var err error
		allowed, err = proposalVisible(action, scopes, role, mode, bound)
		if err != nil {
			return err
		}
	}
	if allowed {
		if action.Payload != nil {
			row["payload"] = action.Payload
		}
		preview := json.RawMessage(field(row, "preview_json"))
		if !json.Valid(preview) {
			return errors.New("invalid proposal preview")
		}
		row["preview"] = preview
	} else {
		row["scopeRevoked"], row["payload"], row["preview"], row["taskId"] = true, object{}, object{}, nil
	}
	delete(row, "payload_json")
	delete(row, "preview_json")
	delete(row, "permission_mode")
	return nil
}

// Preview visibility includes actions requiring confirmation. It never grants execution.
func proposalVisible(action preparedProposal, scopes map[string]proposalScope, role, conversationMode string, bound bool) (bool, error) {
	if role != "ADMIN" && role != "OPERATOR" {
		return false, nil
	}
	mode := "CONFIRM"
	ceiling := len(conversationModes) - 1
	hasExplicitHosts := false
	keys := []string{""}
	if action.ProjectID != "" {
		keys = append(keys, action.ProjectID)
	}
	hosts := map[string]bool{}
	for _, id := range action.ServerIDs {
		hosts[id] = true
	}
	for _, key := range keys {
		scope, ok := scopes[key]
		if !ok {
			continue
		}
		mode = scope.mode
		ceiling = min(ceiling, slices.Index(conversationModes, mode))
		hasExplicitHosts = hasExplicitHosts || len(scope.ServerIDs) > 0
		if slices.Contains(scope.DeniedActions, action.Action) || action.FailureTaskID != "" && slices.Contains(scope.DeniedActions, "diagnose_deployment") || scope.AllowedActions != nil && !slices.Contains(scope.AllowedActions, action.Action) {
			return false, nil
		}
		if !permitsID(scope.ProjectIDs, action.ProjectID) || !permitsID(scope.RepositoryIDs, action.RepositoryID) {
			return false, nil
		}
		for id := range hosts {
			if scope.ServerIDs != nil && !slices.Contains(scope.ServerIDs, id) {
				return false, nil
			}
		}
		for _, id := range action.SourceRepositoryIDs {
			if scope.RepositoryIDs != nil && !slices.Contains(scope.RepositoryIDs, id) {
				return false, nil
			}
		}
		for _, rule := range scope.ActionRules {
			if rule.Effect == "DENY" && rule.Action == action.Action && (rule.Role == "" || rule.Role == role) && (rule.ServerID == "" || hosts[rule.ServerID]) && len(hosts) >= rule.MinimumTargets {
				return false, nil
			}
		}
	}
	if bound {
		mode = conversationModes[min(slices.Index(conversationModes, conversationMode), ceiling)]
	}
	if mode == "READ_ONLY" {
		return false, nil
	}
	switch action.Action {
	case "run_execution_flow":
		if action.ProjectID == "" {
			return false, reject(400, "执行流必须明确指定项目")
		}
	case "publish_source_branch", "open_pull_request":
		if action.ProjectID == "" || action.RepositoryID == "" {
			return false, reject(400, "AI 源代码写操作必须明确指定项目和仓库")
		}
	default:
		if len(hosts) == 0 {
			return false, reject(400, "AI 执行必须明确指定目标服务器")
		}
		if mode == "FULL_CONTROL" && !bound && !hasExplicitHosts {
			return false, nil
		}
	}
	return true, nil
}

func (q *request) rejectAgentProposal() (any, error) {
	id := chi.URLParam(q.Request, "id")
	result, err := q.write(signed, false, func(q *request) (any, error) {
		return rundecision.RejectProposal(q.Context(), q.tx, q.user.ID, id)
	})
	if err != nil {
		return nil, err
	}
	decision := result.(rundecision.Result)
	if decision.Code != 200 {
		return nil, reject(decision.Code, decision.Message)
	}
	// Commit the operator's rejection independently of rendering the current preview.
	return q.write(signed, false, func(q *request) (any, error) {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		rows, err := q.rows(proposalViewQuery+"p.id=? and p.created_by=?", id, q.user.ID)
		if err != nil {
			return nil, err
		}
		if len(rows) != 1 {
			return nil, errors.New("missing rejected proposal")
		}
		scopes, err := q.proposalScopes()
		if err != nil {
			return nil, err
		}
		if err := presentAgentProposal(rows[0], scopes, q.user.Role, false); err != nil {
			return nil, err
		}
		return object{"proposal": rows[0]}, nil
	})

}
