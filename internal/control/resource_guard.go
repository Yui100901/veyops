package control

import (
	"slices"

	"github.com/google/uuid"
)

// Authorization is opt-in per handler. The handler must also check actual
// resource ownership, including targets resolved during a write transaction.
func allowsResourceScope(method, path string) bool {
	switch method + " " + path {
	case "GET " + propertyRules, "POST " + propertyRules, "PUT " + propertyRules + "/{ruleId}", "DELETE " + propertyRules + "/{ruleId}":
		return true
	case "GET " + logGrant:
		return true
	case "GET " + eventGrant, "GET " + eventGrant + "/{eventId}", "GET " + eventSubs, "POST " + eventSubs, "DELETE " + eventSubs + "/{consumer}", "GET " + eventSubs + "/{consumer}/deliveries":
		return true
	case "GET " + grantPath, "GET " + permitPath + "/data", "POST " + permitPath + "/approve", "GET " + permitPath + "/tasks/{id}", "GET " + grantBase + "/search", "POST " + grantBase + "/resolve",
		"POST " + permitPath + "/actions/preview", "POST " + permitPath + "/actions/execute", "POST " + permitPath + "/actions/confirmation", "POST " + permitPath + "/actions/retry-preview":
		return true
	case "GET modules", "GET auth/me", "POST auth/logout", "POST auth/change-password", "POST auth/dismiss-password-reminder",
		"GET notifications", "GET notifications/unread-count", "PATCH notifications/read-all", "PATCH notifications/{id}/read",
		"GET notifications/flows", "PUT notifications/flows",
		"GET access/history", "GET access/history/{id}", "GET access/artifacts", "GET access/workspace", "POST access/preview", "POST access/run", "POST commands/execute",
		"GET access/approvals", "POST access/approvals", "POST access/approvals/{id}/decision",
		"POST access/approvals/{id}/withdraw", "POST access/approvals/{id}/execute":
		return true
	}
	return false
}

func (q *request) checkScopeRoleChange(id, role string) error {
	scope, e := q.resourceScopeFor(id)
	if e != nil || !scope.Restricted {
		return e
	}
	if role == "ADMIN" {
		return reject(409, "请先将此账号改为全局访问，再授予管理员角色")
	}
	// A subsequent promotion must not resurrect write grants silently.
	if role == "VIEWER" {
		scope.RunEnvironmentIDs = []string{}
		scope.CommandServerIDs = []string{}
	}
	scope.Revision = uuid.NewString()
	_, e = q.exec("update system_settings set value_json=?,updated_at=? where key=?", encode(scope), now(), resourceUserPrefix+id)
	return e
}

func (q *request) authorizeCommandSelection(s selectedHosts) error {
	// Check explicit targets before resolving selectors or replaying a previous
	// confirmation. In particular, saved groups can change without permission edits.
	if len(s.ServerIDs) == 0 || len(s.GroupIDs)+len(s.DeploymentIDs)+len(s.ProjectIDs)+len(s.EnvironmentIDs)+len(s.Tags) > 0 || s.Source != "" || s.Saved != "" {
		return reject(403, "请明确选择已授予命令权限的服务器")
	}
	scope, e := q.resourceScopeFor(q.user.ID)
	if e != nil {
		return e
	}
	for _, id := range s.ServerIDs {
		if !scope.Restricted || !slices.Contains(scope.ServerIDs, id) || !slices.Contains(scope.CommandServerIDs, id) {
			return reject(403, "命令目标超出授权范围")
		}
	}
	return nil
}
