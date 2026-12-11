package control

import (
	"database/sql"
	"errors"
)

type ownedConversation struct {
	mode    string
	page    object
	project string
}

func (q *request) ownedConversation(id string) (ownedConversation, error) {
	var result ownedConversation
	rows, err := q.rows(`select c.permission_mode,c.project_id,(select content_json from ai_messages m where m.conversation_id=c.id and m.role='PAGE_CONTEXT' order by created_at,id limit 1) as page
		from ai_conversations c where c.id=? and c.user_id=?`, id, q.user.ID)
	if err != nil {
		return result, err
	}
	if len(rows) == 0 {
		return result, reject(404, "对话不存在")
	}
	row := rows[0]
	result.mode = field(row, "permission_mode")
	result.page, err = parseObject(row["page"])
	if err != nil {
		return result, err
	}
	result.project, err = q.conversationPageAccess(result.page, field(row, "project_id"))
	return result, err
}

// Re-resolve the stored page before reading or editing. Conversation ownership alone does
// not preserve access to a task, repository, project or set of command targets.
func (q *request) conversationPageAccess(page object, requested string) (string, error) {
	project, service := "", ""
	var hosts, repos []string
	var err error
	action := "list_projects"
	switch field(page, "kind") {
	case "":
		if page != nil {
			return "", reject(400, "无效会话上下文")
		}
		if requested == "" {
			return "", nil
		}
		project = requested
	case "COMMAND_TARGETS":
		action = "inspect_servers"
		project = requested
		seen := map[string]bool{}
		for _, v := range items(page["serverIds"]) {
			id, ok := v.(string)
			if !ok || seen[id] {
				return "", reject(404, "部分 AI 运维目标已移除或停用")
			}
			seen[id] = true
			var active bool
			if err = q.row("select exists(select 1 from servers where id=? and is_active=1)", id).Scan(&active); err != nil {
				return "", err
			}
			if !active {
				return "", reject(404, "部分 AI 运维目标已移除或停用")
			}
			hosts = append(hosts, id)
		}
	case "REPOSITORY":
		repo := field(page, "repositoryId")
		err = q.row("select project_id from repositories where id=?", repo).Scan(&project)
		repos = []string{repo}
		service = field(page, "serviceId")
	case "SERVICE":
		service = field(page, "serviceId")
	case "PIPELINE":
		var raw string
		err = q.row(`select p.project_id,coalesce(p.service_id,''),v.definition_json from pipelines p join pipeline_versions v on v.pipeline_id=p.id and v.version=p.current_version where p.id=?`, page["pipelineId"]).Scan(&project, &service, &raw)
		if err == nil {
			def, e := parseObject(raw)
			if e != nil {
				return "", e
			}
			repos = append(repos, field(def, "repositoryId"))
			for _, node := range items(def["nodes"]) {
				if at(node, "type") == "CHECKOUT" {
					repos = append(repos, field(obj(node), "repositoryId"))
				}
			}
		}
	case "TASK":
		id := field(page, "taskId")
		if err = q.checkConversationResource(object{"kind": "TASK", "id": id}); err != nil {
			return "", err
		}
		err = q.row("select coalesce(project_id,''),coalesce(service_id,'') from tasks where id=? and deleted_at is null", id).Scan(&project, &service)
	case "OPERATION_PLAN":
		project = requested
		if plan := field(page, "operationPlanId"); plan != "" {
			var raw string
			err = q.row("select v.definition_json from operation_plans p join operation_plan_versions v on v.plan_id=p.id and v.version=p.current_version where p.id=? and p.enabled=1", plan).Scan(&raw)
			if err == nil {
				def, e := parseObject(raw)
				if e != nil {
					return "", e
				}
				if scope := field(def, "projectId"); scope != "" {
					project = scope
				}
			}
		}
	default:
		return "", reject(400, "无效会话上下文")
	}
	if err == nil && service != "" {
		var owner string
		err = q.row("select project_id from services where id=?", service).Scan(&owner)
		if err == nil && project != "" && project != owner {
			return "", reject(403, "AI 上下文服务与项目不一致")
		}
		project = owner
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", reject(404, "AI 上下文资源不存在")
	}
	if err != nil {
		return "", err
	}
	if requested != "" && project != requested {
		return "", reject(403, "AI 上下文与当前项目不一致")
	}
	if project != "" {
		if err = q.project(project); err != nil {
			return "", err
		}
	}
	return project, q.conversationReadAccess(action, project, hosts, repos)
}
