package control

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/Yui100901/veyops/internal/agentreceipt"
	"github.com/go-chi/chi/v5"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

const revokedHistory = "账号角色或资源授权已更改，当前权限无法核实此条历史消息的访问范围。"
const unverifiedHistory = "这条旧消息缺少权限记录，当前权限无法核实它涉及的全部资源。"

type historyAccess struct {
	policyOrder                  []string
	key                          string
	unrestricted, legacyReadable bool
	scopes                       []proposalScope
}

func (q *request) conversationMessages() (any, error) {
	id := chi.URLParam(q.Request, "id")
	conversation, err := q.ownedConversation(id)
	if err != nil {
		return nil, err
	}
	access, err := q.historyGrants(conversation.page, conversation.project)
	if err != nil {
		return nil, err
	}
	return q.historyMessages(id, conversation.mode, access)
}

func (q *request) historyGrants(page object, project string) (historyAccess, error) {
	rows, err := q.rows("select scope_key,project_id,mode,scope_json from ai_permission_policies")
	if err != nil {
		return historyAccess{}, err
	}
	order := collate.New(language.AmericanEnglish)
	slices.SortFunc(rows, func(a, b object) int { return order.CompareString(field(a, "scope_key"), field(b, "scope_key")) })
	grants := historyAccess{unrestricted: true}
	tuples := make([][3]string, 0, len(rows))
	for _, row := range rows {
		raw := field(row, "scope_json")
		var scope *proposalScope
		if err = json.Unmarshal([]byte(raw), &scope); err != nil {
			return historyAccess{}, err
		}
		if scope == nil {
			return historyAccess{}, errors.New("invalid history access policy")
		}
		if scope.ProjectIDs != nil || scope.ServerIDs != nil || scope.RepositoryIDs != nil || scope.AllowedActions != nil || len(scope.DeniedActions) > 0 || len(scope.ActionRules) > 0 {
			grants.unrestricted = false
		}
		if id := field(row, "project_id"); id == "" || id == project {
			grants.scopes = append(grants.scopes, *scope)
		}
		grants.policyOrder = append(grants.policyOrder, field(row, "scope_key"))
		tuples = append(tuples, [3]string{field(row, "scope_key"), field(row, "mode"), raw})
	}
	grants.key = selectionHash([]any{q.user.ID, q.user.Role, tuples})
	// conversationPageAccess already checked the immutable selection against current grants.
	commandPage := page["kind"] == "COMMAND_TARGETS" && len(items(page["serverIds"])) > 0
	grants.legacyReadable = q.user.Role == "ADMIN" && (grants.unrestricted || commandPage)
	return grants, nil
}

func (h *historyAccess) legacyToolAllowed(name string) bool {
	switch name {
	case "inspect_servers", "execute_command", "initialize_component":
	default:
		return false
	}
	for _, scope := range h.scopes {
		if slices.Contains(scope.DeniedActions, name) || scope.AllowedActions != nil && !slices.Contains(scope.AllowedActions, name) {
			return false
		}
		for _, rule := range scope.ActionRules {
			if rule.Action == name && rule.Effect == "DENY" {
				return false
			}
		}
	}
	return true
}

func (h *historyAccess) text(role string, content object) string {
	if role != "USER" {
		if key, marked := content["accessKey"]; marked {
			h.legacyReadable = false
			if key != h.key {
				return revokedHistory
			}
		} else {
			if role == "TOOL" && !h.unrestricted {
				h.legacyReadable = h.legacyReadable && h.legacyToolAllowed(field(content, "name"))
			}
			if !h.legacyReadable || (role != "TOOL" && role != "ASSISTANT") {
				return unverifiedHistory
			}
		}
	}
	text := field(content, "text")
	if role == "TOOL" {
		var receipt struct {
			Status     string          `json:"status"`
			ProposalID string          `json:"proposalId"`
			ExpiresAt  json.RawMessage `json:"expiresAt,omitempty"`
		}
		if json.Unmarshal([]byte(text), &receipt) == nil && receipt.ProposalID != "" && (receipt.Status == "PENDING_CONFIRMATION" || receipt.Status == "GRAPH_RUN_CREATED") {
			return jsJSON(receipt)
		}
	}
	return text
}

func (q *request) historyMessages(id, mode string, access historyAccess) ([]object, error) {
	rows, err := q.rows("select id,role,content_json,tool_call_json,created_at from ai_messages where conversation_id=? and role<>'PAGE_CONTEXT' order by created_at,id", id)
	if err != nil {
		return nil, err
	}
	pending := map[string]object{}
	for _, row := range rows {
		content, err := parseObject(row["content_json"])
		if err != nil {
			return nil, err
		}
		var metadata any
		raw := field(row, "tool_call_json")
		if raw != "" {
			if err = json.Unmarshal([]byte(raw), &metadata); err != nil {
				return nil, err
			}
		}
		meta := obj(metadata)
		if meta["Kind"] == "tool-receipt-v1" || meta["Kind"] == "tool-turn-v1" {
			if meta["Mode"] != mode {
				content = object{"accessKey": nil, "text": ""}
			} else if proposal := field(meta, "Proposal"); proposal != "" && meta["State"] == "running" {
				pending[proposal] = content
			}
		}
		row["content"] = content
	}
	if len(pending) > 0 {
		proposals, err := q.rows("select id,status,task_id from ai_action_proposals where conversation_id=? and created_by=?", id, q.user.ID)
		if err != nil {
			return nil, err
		}
		for _, p := range proposals {
			if msg := pending[field(p, "id")]; msg != nil {
				receipt := struct {
					Status         string `json:"status"`
					ProposalID     string `json:"proposalId"`
					ProposalStatus string `json:"proposalStatus"`
					TaskID         string `json:"taskId,omitempty"`
				}{"RECONCILE", field(p, "id"), field(p, "status"), field(p, "task_id")}
				msg["text"] = jsJSON(receipt)
			}
		}
	}
	// A dead writer cannot append another reply. Read the lease in the
	// same snapshot as history, without changing or replaying any receipt.
	var live bool
	if err := q.row("select exists(select 1 from system_settings where key=? and updated_at>?)",
		agentreceipt.ChatKey(id), now()-agentreceipt.ChatLeaseDuration.Milliseconds()).Scan(&live); err != nil {
		return nil, err
	}
	result := make([]object, 0, len(rows))
	for _, row := range rows {
		content := obj(row["content"])
		role := field(row, "role")
		msg := object{"id": row["id"], "role": role, "createdAt": row["created_at"], "content": access.text(role, content)}
		if run := field(content, "requestId"); role == "USER" && run != "" {
			switch row["tool_call_json"] {
			case `{"kind":"model-request-failed"}`:
				msg["turnState"] = "RETRYABLE"
				msg["retryRunId"] = run
			case `{"kind":"model-request-complete"}`:
				msg["turnState"] = "COMPLETED"
			case `{"kind":"model-request-interrupted"}`:
				msg["turnState"] = "INTERRUPTED"
			default:
				msg["turnState"] = "INTERRUPTED"
				if live && row["tool_call_json"] == nil {
					msg["turnState"] = "RECEIVED"
				}
			}
		}
		result = append(result, msg)
	}
	return result, nil
}
