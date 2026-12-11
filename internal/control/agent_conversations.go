package control

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) conversationRoutes(r chi.Router) {
	a.direct(r, "POST", "ai/proposals/{id}/reject", 201, signed, (*request).rejectAgentProposal)
	a.route(r, "GET", "ai/proposals", 200, signed, (*request).listAgentProposals)
	a.route(r, "GET", "ai/conversations/{id}/proposals", 200, signed, (*request).listAgentProposals)
	a.route(r, "GET", "ai/conversations", 200, signed, (*request).listConversations)
	a.route(r, "POST", "ai/conversations", 201, signed, (*request).createConversation)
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

func (q *request) conversations(id string) ([]object, error) {
	sql := `select c.id,c.title,c.project_id as "projectId",c.created_at as "createdAt",c.updated_at as "updatedAt",
		c.permission_mode as mode,c.resources_json,m.content_json,s.mode as system_mode,s.scope_json as system_scope,
		p.mode as project_mode,p.scope_json as project_scope,u.role from ai_conversations c join users u on u.id=c.user_id
		left join ai_permission_policies s on s.scope_key='system' left join ai_permission_policies p on p.project_id=c.project_id
		left join ai_messages m on m.id=(select m2.id from ai_messages m2 where m2.conversation_id=c.id and m2.role='PAGE_CONTEXT' order by m2.created_at,m2.id limit 1)
		where c.user_id=? and u.status='ACTIVE'`
	args := []any{q.user.ID}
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

func (q *request) listConversations() (any, error) { return q.conversations("") }

func (q *request) createConversation() (any, error) {
	b, err := q.body("title", "mode", "resources")
	if err != nil {
		return nil, err
	}
	title := "新会话"
	if _, ok := b["title"]; ok {
		title = strings.TrimSpace(field(b, "title"))
		if !validText(title, 1, 100) {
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
	id := uuid.NewString()
	at := now()
	_, err = q.exec("insert into ai_conversations(id,user_id,title,permission_mode,resources_json,created_at,updated_at) values(?,?,?,?,?,?,?)", id, q.user.ID, title, mode, encode(resources), at, at)
	if err != nil {
		return nil, err
	}
	result, err := q.conversations(id)
	if err != nil {
		return nil, err
	}
	if len(result) != 1 {
		return nil, errors.New("new conversation is unavailable")
	}
	return result[0], nil
}
