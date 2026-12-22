package control

import (
	"database/sql"
	"errors"
	"github.com/Yui100901/veyops/internal/agentpolicy"
	"math"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) agentPolicyRoutes(r chi.Router) {
	a.route(r, "GET", "ai/policies", 200, signed, (*request).agentPolicies)
	a.route(r, "PATCH", "ai/policies", 200, admin, (*request).saveAgentPolicy)
	a.route(r, "DELETE", "ai/policies/projects/{project}", 200, admin, (*request).resetAgentPolicy)
}

func (q *request) agentPolicies() (any, error) {
	rows, err := q.rows("select mode,project_id,scope_json from ai_permission_policies order by scope_key")
	if err != nil {
		return nil, err
	}
	system := object{"mode": "CONFIRM"}
	configured := false
	projects := []object{}
	for _, row := range rows {
		scope, err := parseObject(row["scope_json"])
		if err != nil || scope == nil {
			return nil, errors.New("invalid persisted AI permission scope")
		}
		scope["mode"] = row["mode"]
		if row["project_id"] == nil {
			system, configured = scope, true
		} else if q.api.Plan.Has("projects") {
			scope["projectId"] = row["project_id"]
			projects = append(projects, scope)
		}
	}
	return object{"systemConfigured": configured, "system": system, "projects": projects}, nil
}

func (q *request) saveAgentPolicy() (any, error) {
	body, err := q.body("mode", "projectId", "serverIds", "projectIds", "repositoryIds",
		"approvedPipelineHashes", "allowedActions", "deniedActions", "requireConfirmActions", "actionRules")
	if err != nil {
		return nil, err
	}
	if !q.api.Plan.Has("projects") && (body["projectId"] != nil || len(items(body["projectIds"])) > 0) {
		return nil, reject(409, "项目模块未启用")
	}
	if err := validateAgentPolicy(body); err != nil {
		return nil, err
	}
	if err := q.graphLock(); err != nil {
		return nil, err
	}
	key, kind := "system", "SYSTEM"
	project, mode := body["projectId"], field(body, "mode")
	auditID := "system"
	if project != nil {
		auditID = field(body, "projectId")
		if err := q.project(auditID); err != nil {
			return nil, err
		}
		key, kind = "project:"+auditID, "PROJECT"
	}
	delete(body, "projectId")
	delete(body, "mode")
	// Removing conditional restrictions requires an explicit replacement list.
	if _, specified := body["actionRules"]; !specified {
		var existing string
		err := q.row("select scope_json from ai_permission_policies where scope_key=?", key).Scan(&existing)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			prior, err := parseObject(existing)
			if err != nil {
				return nil, err
			}
			if rules, ok := prior["actionRules"]; ok {
				body["actionRules"] = rules
			}
		}
	}
	at := now()
	_, err = q.exec(`insert into ai_permission_policies(id,scope_type,scope_key,project_id,mode,scope_json,created_at,updated_at)
		values(?,?,?,?,?,?,?,?) on conflict(scope_key) do update set mode=excluded.mode,scope_json=excluded.scope_json,updated_at=excluded.updated_at`,
		uuid.NewString(), kind, key, project, mode, encode(body), at, at)
	if err != nil {
		return nil, err
	}
	if err := q.audit("ai.policy.update", "ai_policy", auditID, object{"mode": mode}); err != nil {
		return nil, err
	}
	return q.agentPolicies()
}

func (q *request) resetAgentPolicy() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	if err := q.graphLock(); err != nil {
		return nil, err
	}
	if err := q.project(project); err != nil {
		return nil, err
	}
	if _, err := q.exec("delete from ai_permission_policies where scope_type='PROJECT' and project_id=?", project); err != nil {
		return nil, err
	}
	if err := q.audit("ai.policy.inherit", "ai_policy", project, nil); err != nil {
		return nil, err
	}
	return q.agentPolicies()
}

var agentReadAndDraftActions = []string{
	"list_server_images", "browse_image_registry", "advise_project", "list_project_resources",
	"draft_execution_graph", "suggest_operation_plan", "list_operation_plans", "list_execution_flows",
	"inspect_servers", "diagnose_deployment", "draft_source_change", "list_servers", "list_projects",
	"list_tasks", "get_task", "get_project", "query_pipeline", "draft_pipeline",
	"analyze_repository_deployment", "draft_operation_plan", "get_operation_plan",
}

func agentPolicyID(value string) bool {
	return len(value) == 36 && uuid.Validate(value) == nil
}

func validateAgentPolicy(body object) error {
	mode := field(body, "mode")
	if !slices.Contains([]string{"READ_ONLY", "CONFIRM", "FULL_CONTROL"}, mode) {
		return reject(400, "AI 权限模式无效")
	}
	if _, present := body["projectId"]; present && !agentPolicyID(field(body, "projectId")) {
		return reject(400, "项目标识无效")
	}
	for _, key := range []string{"serverIds", "projectIds", "repositoryIds", "approvedPipelineHashes", "allowedActions", "deniedActions", "requireConfirmActions"} {
		value, present := body[key]
		if !present {
			continue
		}
		list, ok := value.([]any)
		actionList := key == "allowedActions" || key == "deniedActions" || key == "requireConfirmActions"
		if !ok || len(list) > 100 || (actionList && len(list) > 20) {
			return reject(400, "AI 策略列表无效："+key)
		}
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				return reject(400, "AI 策略条目无效："+key)
			}
			switch {
			case actionList:
				if !agentpolicy.IsWrite(s) && !slices.Contains(agentReadAndDraftActions, s) {
					return reject(400, "AI 策略包含未注册的操作类型")
				}
			case key == "approvedPipelineHashes":
				if !targetDigest.MatchString(s) {
					return reject(400, "流水线批准摘要无效")
				}
			default:
				if !agentPolicyID(s) {
					return reject(400, "AI 策略资源标识无效："+key)
				}
			}
		}
	}
	if mode == "FULL_CONTROL" && len(items(body["serverIds"])) == 0 {
		return reject(400, "完全控制模式必须明确指定授权服务器范围")
	}
	if value, present := body["actionRules"]; present {
		rules, ok := value.([]any)
		if !ok || len(rules) > 32 {
			return reject(400, "AI 条件规则列表无效")
		}
		for _, value := range rules {
			if err := validateAgentRule(obj(value)); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateAgentRule(rule object) error {
	action := field(rule, "action")
	if !agentpolicy.IsWrite(action) || !slices.Contains([]string{"DENY", "CONFIRM"}, field(rule, "effect")) {
		return reject(400, "AI 条件规则的操作或效果无效")
	}
	for key, value := range rule {
		switch key {
		case "action", "effect":
		case "role":
			if !slices.Contains([]string{"ADMIN", "OPERATOR"}, field(rule, key)) {
				return reject(400, "AI 条件规则角色无效")
			}
		case "serverId", "minimumTargets":
			if action == "publish_source_branch" || action == "open_pull_request" {
				return reject(400, "仓库写入规则仅支持按角色限制")
			}
			if key == "serverId" {
				if !agentPolicyID(field(rule, key)) {
					return reject(400, "AI 条件规则服务器标识无效")
				}
			} else if n, ok := value.(float64); !ok || n < 1 || n > 100 || n != math.Trunc(n) {
				return reject(400, "AI 条件规则目标数量无效")
			}
		default:
			return reject(400, "AI 条件规则包含未知字段："+key)
		}
	}
	return nil
}
