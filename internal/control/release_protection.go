package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const releaseProtectionPrefix = "access:production:"

// Only enabled policies are persisted. Re-enabling protection always issues
// a fresh revision, including when the list of approvers has not changed.
type releaseProtection struct {
	EnvironmentID string   `json:"environmentId"`
	Revision      string   `json:"revision"`
	ApproverIDs   []string `json:"approverIds"`
}

func parseProtection(key, raw string) (releaseProtection, error) {
	var p releaseProtection
	if json.Unmarshal([]byte(raw), &p) != nil || p.EnvironmentID == "" || key != releaseProtectionPrefix+p.EnvironmentID ||
		p.Revision == "" || len(p.ApproverIDs) == 0 {
		return releaseProtection{}, reject(409, "发布保护设置异常，请联系管理员")
	}
	return p, nil
}

func (q *request) protectionFor(envID string) (releaseProtection, error) {
	var raw string
	key := releaseProtectionPrefix + envID
	err := q.row("select value_json from system_settings where key=?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return releaseProtection{ApproverIDs: []string{}}, nil
	}
	if err != nil {
		return releaseProtection{}, err
	}
	return parseProtection(key, raw)
}

func (q *request) releaseProtections() ([]releaseProtection, error) {
	rows, err := q.rows("select key,value_json from system_settings where key like ? order by key", releaseProtectionPrefix+"%")
	if err != nil {
		return nil, err
	}
	items := make([]releaseProtection, 0, len(rows))
	for _, row := range rows {
		p, err := parseProtection(field(row, "key"), field(row, "value_json"))
		if err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	return items, nil
}

type productionBoundary struct {
	policy releaseProtection
	env    releaseEnvironment
}

func (q *request) productionBoundaries() ([]productionBoundary, error) {
	policies, err := q.releaseProtections()
	if err != nil || len(policies) == 0 {
		return nil, err
	}
	envs, err := q.releaseEnvironments()
	if err != nil {
		return nil, err
	}
	byID := make(map[string]releaseEnvironment, len(envs))
	for _, env := range envs {
		byID[env.ID] = env
	}
	boundaries := make([]productionBoundary, 0, len(policies))
	for _, policy := range policies {
		env, ok := byID[policy.EnvironmentID]
		if !ok {
			return nil, reject(409, "受保护的发布环境不存在，请联系管理员")
		}
		boundaries = append(boundaries, productionBoundary{policy, env})
	}
	return boundaries, nil
}

// A second flow on the same host, or an alternate target for the same
// published flow, must not bypass a configured boundary.
func (q *request) productionBoundaryFor(projectID, flowID, serverID string) (productionBoundary, error) {
	boundaries, err := q.productionBoundaries()
	if err != nil {
		return productionBoundary{}, err
	}
	var found productionBoundary
	for _, b := range boundaries {
		if slices.Contains(b.env.ServerIDs, serverID) || b.env.ProjectID == projectID && slices.Contains(b.env.FlowIDs, flowID) {
			if found.policy.EnvironmentID != "" {
				return productionBoundary{}, reject(409, "本次入口和服务器属于不同受保护环境")
			}
			found = b
		}
	}
	return found, nil
}

func (q *request) matchProductionBoundary(projectID, flowID, serverID string) (releaseProtection, error) {
	b, err := q.productionBoundaryFor(projectID, flowID, serverID)
	return b.policy, err
}

// Called inside the graph admission transaction for every native start,
// including batch retries, automated triggers and Agent proposals. The
// approval marker is request-local and is never read from client JSON.
func (q *request) checkProductionBoundary(in graphStart, plan *controlRunPlan) error {
	b, err := q.productionBoundaryFor(in.project, in.flowID, plan.server)
	if err != nil {
		return err
	}
	if b.policy.EnvironmentID == "" {
		if q.approvedEnvironment != "" {
			return reject(409, "发布保护设置已变化，请重新申请")
		}
		return nil
	}
	if q.approvedEnvironment != b.env.ID || in.triggerType != "" && !(in.triggerType == "FLOW_CALL" && in.operation != nil && plan.approval != nil && plan.approval.Operation != nil) || in.defaults ||
		plan.snapshot["resourceEnvironmentId"] != b.env.ID || in.project != b.env.ProjectID ||
		!slices.Contains(b.env.FlowIDs, in.flowID) || !slices.Contains(b.env.ServerIDs, plan.server) {
		return reject(403, "受保护的发布入口或服务器需要独立审批，请通过发布环境发起申请")
	}
	return nil
}

func protectedServerIDs(boundaries []productionBoundary) map[string]bool {
	ids := map[string]bool{}
	for _, b := range boundaries {
		for _, id := range b.env.ServerIDs {
			ids[id] = true
		}
	}
	return ids
}

func (q *request) checkOperationTargets(targets []sshTarget) error {
	if err := q.checkCommandCapabilities(targets); err != nil {
		return err
	}
	boundaries, err := q.productionBoundaries()
	if err != nil {
		return err
	}
	protected := protectedServerIDs(boundaries)
	for _, target := range targets {
		if protected[target.ID] {
			return reject(403, "受保护的服务器不允许直接执行命令或运维方案，请通过发布审批运行")
		}
	}
	return nil
}

func (q *request) requireUnprotectedEnvironment(id string) error {
	policy, err := q.protectionFor(id)
	if err != nil {
		return err
	}
	if policy.EnvironmentID != "" {
		return reject(409, "请先明确关闭发布保护，再修改或删除该环境")
	}
	return nil
}

func (a *API) releaseProtectionRoutes(r chi.Router) {
	a.route(r, "GET", "access/protections", 200, admin, readSnapshot(admin, func(q *request) (any, error) {
		boundaries, err := q.productionBoundaries()
		if err != nil {
			return nil, err
		}
		items := []object{}
		for _, b := range boundaries {
			// Read each candidate once per policy, even on a large fleet.
			scopes := []resourceScope{}
			for _, id := range b.policy.ApproverIDs {
				scope, active, err := q.reviewerScope(id)
				if err != nil {
					return nil, err
				}
				if active {
					scopes = append(scopes, scope)
				}
			}
			blocked := []string{}
			for _, server := range b.env.ServerIDs {
				r := releaseRequest{approvalView: approvalView{EnvironmentID: b.env.ID, ProjectID: b.env.ProjectID, ServerID: server}}
				if !slices.ContainsFunc(scopes, r.visibleTo) {
					blocked = append(blocked, server)
				}
			}
			items = append(items, object{"environmentId": b.policy.EnvironmentID, "revision": b.policy.Revision, "approverIds": b.policy.ApproverIDs, "blockedServerIds": blocked})
		}
		return object{"items": items}, nil
	}))
	a.route(r, "PUT", "access/environments/{id}/protection", 200, admin, (*request).setReleaseProtection)
}

func (q *request) reviewerScope(id string) (resourceScope, bool, error) {
	var active bool
	err := q.row("select exists(select 1 from users where id=? and status='ACTIVE' and must_change_password=0 and role in ('ADMIN','OPERATOR'))", id).Scan(&active)
	if err != nil || !active {
		return resourceScope{}, false, err
	}
	scope, err := q.resourceScopeFor(id)
	return scope, true, err
}

func (q *request) validatePolicyApprovers(env releaseEnvironment, ids []string) error {
	if len(ids) == 0 || !validResourceIDs(ids, 20, func(s string) bool { return validText(s, 1, 128) && !strings.ContainsRune(s, 0) }) {
		return reject(400, "请选择 1 至 20 个不重复的有效审批人")
	}
	for _, id := range ids {
		scope, active, err := q.reviewerScope(id)
		if err != nil {
			return err
		}
		if !active {
			return reject(400, "审批人必须是已启用且已完成首次密码修改的管理员或操作员")
		}
		if scope.Restricted && (!slices.Contains(scope.EnvironmentIDs, env.ID) || !slices.Contains(scope.ProjectIDs, env.ProjectID) || len(resourceIntersection(scope.ServerIDs, env.ServerIDs)) == 0) {
			return reject(400, "审批人需要可见此项目、发布环境及至少一台环境内服务器")
		}
	}
	return nil
}

func (q *request) setReleaseProtection() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	o, err := q.body("enabled", "revision", "environmentRevision", "approverIds")
	if err != nil {
		return nil, err
	}
	var input struct {
		Enabled             bool     `json:"enabled"`
		Revision            string   `json:"revision"`
		EnvironmentRevision string   `json:"environmentRevision"`
		ApproverIDs         []string `json:"approverIds"`
	}
	if json.Unmarshal(q.raw, &input) != nil || o["enabled"] == nil || o["revision"] == nil || input.EnvironmentRevision == "" || (!input.Enabled && len(input.ApproverIDs) > 0) {
		return nil, reject(400, "请提供保护状态、环境版本、保护版本和审批人")
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	prev, err := q.protectionFor(id)
	if err != nil {
		return nil, err
	}
	if prev.Revision != input.Revision {
		return nil, reject(409, "发布保护已变化，请刷新后重试")
	}
	envs, err := q.releaseEnvironments()
	if err != nil {
		return nil, err
	}
	var env releaseEnvironment
	for _, candidate := range envs {
		if candidate.ID == id {
			env = candidate
			break
		}
	}
	if env.ID == "" {
		return nil, reject(404, "发布环境不存在")
	}
	if input.EnvironmentRevision != env.Revision {
		return nil, reject(409, "发布环境已变化，请刷新后重试")
	}
	key := releaseProtectionPrefix + id
	if !input.Enabled {
		if prev.EnvironmentID == "" {
			return nil, reject(409, "该环境未启用发布保护")
		}
		if _, err = q.exec("delete from system_settings where key=?", key); err != nil {
			return nil, err
		}
		return releaseProtection{ApproverIDs: []string{}}, q.audit("access.protection.disable", "release-environment", id, object{"previous": prev})
	}
	// Delegated starts are admitted by a different service, so we cannot
	// enforce the production boundary in mixed mode.
	if q.api.SharedGraph != nil {
		return nil, reject(409, "仅原生执行模式支持启用发布保护")
	}
	if err = q.validatePolicyApprovers(env, input.ApproverIDs); err != nil {
		return nil, err
	}
	c, err := q.resourceCatalog(emptyResourceScope())
	if err != nil {
		return nil, err
	}
	if len(resourceIntersection(env.ServerIDs, c.activeServers())) != len(env.ServerIDs) || len(resourceIntersection(env.FlowIDs, c.publishedFlows(env.ProjectID))) != len(env.FlowIDs) {
		return nil, reject(409, "环境关联的服务器或发布入口不可用，请重新确认环境")
	}
	boundaries, err := q.productionBoundaries()
	if err != nil {
		return nil, err
	}
	for _, b := range boundaries {
		if b.env.ID == id {
			continue
		}
		if len(resourceIntersection(env.ServerIDs, b.env.ServerIDs)) > 0 || env.ProjectID == b.env.ProjectID && len(resourceIntersection(env.FlowIDs, b.env.FlowIDs)) > 0 {
			return nil, reject(409, "请勿让两个受保护环境共用同一服务器或同项目中的执行入口")
		}
	}
	next := releaseProtection{EnvironmentID: id, Revision: uuid.NewString(), ApproverIDs: input.ApproverIDs}
	if err = q.storeResourceRecord(key, next); err != nil {
		return nil, err
	}
	return next, q.audit("access.protection.enable", "release-environment", id, object{"previous": prev, "current": next})
}
