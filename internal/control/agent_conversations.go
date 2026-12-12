package control

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/agentreceipt"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) conversationRoutes(r chi.Router) {
	a.direct(r, "POST", "ai/proposals/{id}/reject", 201, signed, (*request).rejectAgentProposal)
	a.route(r, "GET", "ai/proposals", 200, signed, (*request).listAgentProposals)
	a.route(r, "GET", "ai/conversations/{id}/messages", 200, signed, signedSnapshot((*request).conversationMessages))
	a.route(r, "GET", "ai/conversations/{id}/proposals", 200, signed, (*request).listAgentProposals)
	a.route(r, "GET", "ai/conversations", 200, signed, signedSnapshot((*request).listConversations))
	a.route(r, "POST", "ai/conversations", 201, signed, (*request).saveConversation)
	a.route(r, "PATCH", "ai/conversations/{id}", 200, signed, (*request).saveConversation)
	a.route(r, "DELETE", "ai/conversations/{id}", 204, signed, (*request).deleteConversation)
}

func (q *request) deleteConversation() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	if err := q.graphLock(); err != nil {
		return nil, err
	}
	// An owner may discard even a conversation whose page is no longer
	// accessible. Serialize with chat, proposal creation and late receipts.
	row, err := q.exec("update ai_conversations set updated_at=updated_at where id=? and user_id=?", id, q.user.ID)
	if err != nil {
		return nil, err
	}
	if n, err := row.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, reject(404, "对话不存在")
	}
	// The chat writer renews this lease while waiting on the
	// model. Old USER messages alone cannot distinguish a crash from a reply.
	key := agentreceipt.ChatKey(id)
	if _, err := q.exec("delete from system_settings where key=? and updated_at<=?", key, now()-agentreceipt.ChatLeaseDuration.Milliseconds()); err != nil {
		return nil, err
	}
	var busy bool
	if err := q.row("select exists(select 1 from system_settings where key=?)", key).Scan(&busy); err != nil {
		return nil, err
	}
	if busy {
		return nil, reject(409, "助手正在回复，请在回复完成后删除会话")
	}
	if _, err := q.exec("update ai_action_proposals set status='REJECTED',confirmed_by=?,confirmed_at=? where conversation_id=? and status='PENDING'", q.user.ID, now(), id); err != nil {
		return nil, err
	}
	// Preserve task and incident references to proposals, including those
	// consumed before deletion whose execution result is still outstanding.
	if _, err := q.exec("update ai_action_proposals set conversation_id=null where conversation_id=?", id); err != nil {
		return nil, err
	}
	if _, err := q.exec("delete from ai_messages where conversation_id=?", id); err != nil {
		return nil, err
	}
	if _, err := q.exec("delete from ai_conversations where id=? and user_id=?", id, q.user.ID); err != nil {
		return nil, err
	}
	return nil, q.audit("ai.conversation.delete", "ai_conversation", id, nil)
}

type conversationScope struct {
	ProjectIDs    []string `json:"projectIds"`
	ServerIDs     []string `json:"serverIds"`
	RepositoryIDs []string `json:"repositoryIds"`
	DeniedActions []string `json:"deniedActions"`
}

func permitsID(scope []string, id string) bool {
	return scope == nil || id == "" || slices.Contains(scope, id)
}

var conversationModes = []string{"READ_ONLY", "CONFIRM", "FULL_CONTROL"}

func (q *request) conversations(id, contextProject string) ([]object, error) {
	sql := `select c.id,c.title,c.project_id as "projectId",c.created_at as "createdAt",c.updated_at as "updatedAt",
		c.permission_mode as mode,c.resources_json,m.content_json,s.mode as system_mode,s.scope_json as system_scope,
		p.mode as project_mode,p.scope_json as project_scope,u.role from ai_conversations c join users u on u.id=c.user_id
		left join ai_permission_policies s on s.scope_key='system' left join ai_permission_policies p on p.project_id=coalesce(c.project_id,nullif(?,''))
		left join ai_messages m on m.id=(select m2.id from ai_messages m2 where m2.conversation_id=c.id and m2.role='PAGE_CONTEXT' order by m2.created_at,m2.id limit 1)
		where c.user_id=? and u.status='ACTIVE'`
	args := []any{contextProject, q.user.ID}
	if id != "" {
		sql += " and c.id=?"
		args = append(args, id)
	}
	rows, err := q.rows(sql+" order by c.updated_at desc,c.id", args...)
	if err != nil {
		return nil, err
	}
	out := make([]object, 0, len(rows))
	for _, row := range rows {
		mode := slices.Index(conversationModes, field(row, "mode"))
		if mode < 0 {
			return nil, errors.New("invalid stored conversation mode")
		}
		if row["role"] == "VIEWER" {
			mode = 0
		}
		visible := true
		for _, level := range []string{"system", "project"} {
			raw := row[level+"_scope"]
			if raw == nil {
				continue
			}
			var scope conversationScope
			if err = json.Unmarshal([]byte(field(row, level+"_scope")), &scope); err != nil {
				return nil, err
			}
			ceiling := slices.Index(conversationModes, field(row, level+"_mode"))
			if ceiling < 0 {
				return nil, errors.New("invalid stored policy mode")
			}
			mode = min(mode, ceiling)
			if !permitsID(scope.ProjectIDs, field(row, "projectId")) {
				visible = false
			}
		}
		if !visible {
			continue
		}
		var resources []object
		if err = json.Unmarshal([]byte(field(row, "resources_json")), &resources); err != nil {
			return nil, err
		}
		page, err := parseObject(row["content_json"])
		if err != nil {
			return nil, err
		}
		out = append(out, object{"id": row["id"], "title": row["title"], "projectId": row["projectId"], "createdAt": row["createdAt"],
			"updatedAt": row["updatedAt"], "mode": row["mode"], "effectiveMode": conversationModes[mode], "resources": resources, "context": page})
	}
	return out, nil
}

// A cached session title or a resource identifier can reveal an object
// that is no longer visible after the owner or policy changes.
func (q *request) listConversations() (any, error) {
	rows, err := q.conversations("", "")
	if err != nil {
		return nil, err
	}
	visible := rows[:0]
	for _, row := range rows {
		page := obj(row["context"])
		project := field(row, "projectId")
		if page != nil {
			project, err = q.conversationPageAccess(page, project)
		}
		if err == nil {
			c := ownedConversation{page: page, project: project, mode: field(row, "mode")}
			refs, _ := row["resources"].([]object)
			for _, ref := range refs {
				if err = q.checkChatResource(c, ref); err != nil {
					break
				}
			}
		}
		if err != nil {
			var denied *problem
			if !errors.As(err, &denied) || denied.status >= 500 {
				return nil, err
			}
			err = nil
			continue
		}
		visible = append(visible, row)
	}
	return visible, nil
}

func (q *request) saveConversation() (any, error) {
	b, err := q.body("title", "mode", "resources")
	if err != nil {
		return nil, err
	}
	title := "新会话"
	if _, ok := b["title"]; ok {
		title = strings.TrimSpace(field(b, "title"))
		if !validText(field(b, "title"), 1, 100) || title == "" {
			return nil, reject(400, "会话标题无效")
		}
		title = redactModelText(title, "")
	}
	mode := "READ_ONLY"
	if _, ok := b["mode"]; ok {
		mode = field(b, "mode")
		if !slices.Contains(conversationModes, mode) {
			return nil, reject(400, "会话模式无效")
		}
	}
	if mode != "READ_ONLY" && q.user.Role == "VIEWER" {
		return nil, reject(403, "只读账号仅可使用只读会话")
	}
	resources := []object{}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	var id, contextProject string
	if q.Method == "PATCH" {
		id, err = resourceParam(q, "id")
		if err != nil {
			return nil, err
		}
		conversation, err := q.ownedConversation(id)
		if err != nil {
			return nil, err
		}
		contextProject = conversation.project
	}
	if raw, ok := b["resources"]; ok {
		refs, ok := raw.([]any)
		if !ok || len(refs) > 20 {
			return nil, reject(400, "最多可选择 20 个会话资源")
		}
		seen := map[string]bool{}
		for _, v := range refs {
			ref := obj(v)
			if !known(ref, "kind", "id", "projectId") || !agentPolicyID(field(ref, "id")) {
				return nil, reject(400, "资源标识无效")
			}
			if _, exists := ref["projectId"]; exists {
				if !agentPolicyID(field(ref, "projectId")) {
					return nil, reject(400, "项目标识无效")
				}
				ref["projectId"] = strings.ToLower(field(ref, "projectId"))
			}
			ref["id"] = strings.ToLower(field(ref, "id"))
			key := field(ref, "kind") + ":" + field(ref, "id")
			if seen[key] {
				return nil, reject(400, "资源重复")
			}
			seen[key] = true
			if err = q.checkConversationResource(ref); err != nil {
				return nil, err
			}
			resources = append(resources, ref)
		}
	}
	at := now()
	if id != "" {
		set := []string{"updated_at=?"}
		args := []any{at}
		if _, ok := b["title"]; ok {
			set = append(set, "title=?")
			args = append(args, title)
		}
		if _, ok := b["mode"]; ok {
			set = append(set, "permission_mode=?")
			args = append(args, mode)
		}
		if _, ok := b["resources"]; ok {
			set = append(set, "resources_json=?")
			args = append(args, encode(resources))
		}
		if _, err = q.exec("update ai_conversations set "+strings.Join(set, ",")+" where id=? and user_id=?", append(args, id, q.user.ID)...); err != nil {
			return nil, err
		}
	} else {
		id = uuid.NewString()
		_, err = q.exec("insert into ai_conversations(id,user_id,title,permission_mode,resources_json,created_at,updated_at) values(?,?,?,?,?,?,?)", id, q.user.ID, title, mode, encode(resources), at, at)
	}
	if err != nil {
		return nil, err
	}
	result, err := q.conversations(id, contextProject)
	if err != nil {
		return nil, err
	}
	if len(result) != 1 {
		return nil, errors.New("saved conversation is unavailable")
	}
	return result[0], nil
}
