package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) agentFailureRoutes(r chi.Router) {
	const path = "ai/services/{serviceId}/environments/{environmentId}/failure-handling"
	a.route(r, "GET", path, 200, signed, signedSnapshot((*request).getFailureHandling))
	a.route(r, "PATCH", path, 200, admin, (*request).configureFailureHandling)
}

var failurePlans = map[string]string{
	"docker":  "41000000-0000-4000-8000-000000000002",
	"node":    "41000000-0000-4000-8000-000000000003",
	"nginx":   "41000000-0000-4000-8000-000000000004",
	"compose": "41000000-0000-4000-8000-000000000005",
}

type failureScope struct {
	project, service, environment string
}

func (q *request) failureScope() (failureScope, error) {
	var scope failureScope
	service, err := resourceParam(q, "serviceId")
	if err != nil {
		return scope, err
	}
	environment, err := resourceParam(q, "environmentId")
	if err != nil {
		return scope, err
	}
	scope.service, scope.environment = service, environment
	err = q.row(`select p.id from services s join projects p on p.id=s.project_id
		join environments e on e.project_id=p.id where s.id=? and e.id=? and p.deleted_at is null`,
		service, environment).Scan(&scope.project)
	if errors.Is(err, sql.ErrNoRows) {
		return scope, reject(404, "所选服务和环境必须属于同一个有效项目")
	}
	return scope, err
}

func (q *request) getFailureHandling() (any, error) {
	query := q.URL.Query()
	task := query.Get("taskId")
	if query.Has("taskId") && (len(query["taskId"]) != 1 || !agentPolicyID(task)) {
		return nil, reject(400, "任务标识无效")
	}
	scope, err := q.failureScope()
	if err != nil {
		return nil, err
	}
	return q.failureView(scope, task)
}

func (q *request) configureFailureHandling() (any, error) {
	body, err := q.body("enabled", "component")
	if err != nil {
		return nil, err
	}
	enabled, ok := body["enabled"].(bool)
	if !ok || body["component"] != nil && failurePlans[field(body, "component")] == "" {
		return nil, reject(400, "故障处理配置无效")
	}
	if err := q.graphLock(); err != nil {
		return nil, err
	}
	scope, err := q.failureScope()
	if err != nil {
		return nil, err
	}
	// A repeated save must preserve both the revision and outstanding approvals.
	var revision string
	err = q.row(`insert into ai_failure_settings(service_id,environment_id,enabled,component,revision)
		values(?,?,?,?,?) on conflict(service_id,environment_id) do update set
		enabled=excluded.enabled,component=excluded.component,revision=excluded.revision
		where ai_failure_settings.enabled<>excluded.enabled or ai_failure_settings.component is distinct from excluded.component
		returning revision`, scope.service, scope.environment, flag(enabled), body["component"], uuid.NewString()).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return q.failureView(scope, "")
	}
	if err != nil {
		return nil, err
	}
	stale, err := q.rows(`update ai_failure_incidents set status='MANUAL',summary=?,updated_at=?
		where service_id=? and environment_id=? and status in ('PENDING','DIAGNOSING','AWAITING_APPROVAL')
		returning task_id,proposal_id`, "故障处理设置或执行权限已改变，请人工核查。", now(), scope.service, scope.environment)
	if err != nil {
		return nil, err
	}
	for _, incident := range stale {
		if id := field(incident, "proposal_id"); id != "" {
			if _, err := q.exec("update ai_action_proposals set status='EXPIRED' where id=? and status='PENDING'", id); err != nil {
				return nil, err
			}
		}
		if err := q.audit("ai.failure.manual", "task", incident["task_id"], nil); err != nil {
			return nil, err
		}
	}
	if err := q.audit("ai.failure.configure", "service", scope.service, object{
		"environmentId": scope.environment, "enabled": enabled, "component": body["component"],
	}); err != nil {
		return nil, err
	}
	return q.failureView(scope, "")
}

type failurePayload struct {
	Targets      []sshTarget
	repos        []string
	GraphCommand struct {
		Token, RunID, NodeRowID, ServiceID string
		Cleanup                            bool
	}
	Pipeline struct {
		ProjectID, ServiceID, EnvironmentID, Mode string
		Definition                                struct {
			RepositoryID, BuildLocation string
			Nodes                       []struct{ Type, RepositoryID string }
		}
	}
}

// Diagnosis uses read grants. An action allowlist only constrains the subsequent repair.
func (p *failurePayload) readable(project string, policies map[string]proposalScope) bool {
	if p.Pipeline.ProjectID != project || p.Targets == nil {
		return false
	}
	for _, key := range []string{"", project} {
		scope := policies[key]
		if !permitsID(scope.ProjectIDs, project) || slices.Contains(scope.DeniedActions, "diagnose_deployment") {
			return false
		}
		for _, host := range p.Targets {
			if host.ID == "" || !permitsID(scope.ServerIDs, host.ID) {
				return false
			}
		}
		for _, id := range p.repos {
			if !permitsID(scope.RepositoryIDs, id) {
				return false
			}
		}
		def := p.Pipeline.Definition
		if def.RepositoryID != "" && def.RepositoryID != "00000000-0000-4000-8000-000000000000" && scope.RepositoryIDs != nil && !slices.Contains(scope.RepositoryIDs, def.RepositoryID) {
			return false
		}
		for _, node := range def.Nodes {
			if node.Type == "CHECKOUT" && !permitsID(scope.RepositoryIDs, node.RepositoryID) {
				return false
			}
		}
	}
	return true
}

func (q *request) failureView(scope failureScope, task string) (any, error) {
	var enabled int
	var component *string
	var revision string
	err := q.row(`select enabled,component,revision from ai_failure_settings where service_id=? and environment_id=?`,
		scope.service, scope.environment).Scan(&enabled, &component, &revision)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	policies, err := q.proposalScopes()
	if err != nil {
		return nil, err
	}
	query := `select i.*,t.payload_json,t.task_type,t.project_id,u.role,u.status as actor_status,u.must_change_password,
		p.created_by,p.expires_at,p.status as proposal_status,p.policy_snapshot_json
		from ai_failure_incidents i join tasks t on t.id=i.task_id join users u on u.id=t.created_by
		left join ai_action_proposals p on p.id=i.proposal_id where i.service_id=? and i.environment_id=?`
	args := []any{scope.service, scope.environment}
	if task != "" {
		query += " and i.task_id=?"
		args = append(args, task)
	}
	rows, err := q.rows(query+" order by i.created_at desc limit 50", args...)
	if err != nil {
		return nil, err
	}
	// Each pending incident shares this service/environment's current plan and target.
	target := sync.OnceValues(func() (sshTarget, error) {
		if enabled != 1 || component == nil || failurePlans[*component] == "" {
			return sshTarget{}, nil
		}
		return q.failureTarget(scope, failurePlans[*component])
	})
	incidents := make([]object, 0, len(rows))
	for _, row := range rows {
		payload, ok, err := q.loadFailurePayload(field(row, "task_id"), scope.project, field(row, "task_type"), field(row, "payload_json"))
		if err != nil {
			return nil, err
		}
		if !ok || payload.Pipeline.ServiceID != scope.service || payload.Pipeline.EnvironmentID != scope.environment || !payload.readable(scope.project, policies) {
			continue
		}
		expires, _ := row["expires_at"].(int64)
		canReject := row["status"] == "AWAITING_APPROVAL" && row["proposal_status"] == "PENDING" &&
			row["created_by"] == q.user.ID && expires > now()
		canApprove := false
		if canReject && q.user.Role != "VIEWER" && row["revision"] == revision {
			canApprove, err = payload.approvable(scope, row, policies, target)
			if err != nil {
				return nil, err
			}
			if snapshot, _ := parseObject(row["policy_snapshot_json"]); canApprove && snapshot["kind"] == repairKind {
				candidate, e := q.repairCandidate(field(row, "task_id"), field(row, "proposal_id"), "AWAITING_APPROVAL")
				if e != nil {
					return nil, e
				}
				canApprove = candidate != nil && !candidate.automatic && candidate.grant == row["policy_snapshot_json"]
			}
		}
		findings := json.RawMessage(field(row, "findings_json"))
		if !json.Valid(findings) {
			return nil, errors.New("invalid stored failure findings")
		}
		incidents = append(incidents, object{
			"taskId": row["task_id"], "status": row["status"], "summary": row["summary"], "findings": findings,
			"proposalId": row["proposal_id"], "repairTaskId": row["repair_task_id"], "canReject": canReject,
			"canApprove": canApprove, "createdAt": row["created_at"], "updatedAt": row["updated_at"],
		})
	}
	return object{"enabled": enabled == 1, "component": component, "incidents": incidents}, nil
}

// This only controls the approval affordance. Confirmation must revalidate the action.
func (p *failurePayload) approvable(scope failureScope, row object, policies map[string]proposalScope, target func() (sshTarget, error)) (bool, error) {
	if row["task_type"] != "PIPELINE" && row["task_type"] != "GRAPH_MODULE" || row["project_id"] != scope.project ||
		row["actor_status"] != "ACTIVE" || row["must_change_password"] != int64(0) ||
		p.Pipeline.ServiceID != scope.service || p.Pipeline.EnvironmentID != scope.environment ||
		len(p.Targets) != 1 || p.Targets[0].Nonce == "" || field(row, "proposal_id") == "" {
		return false, nil
	}
	for _, key := range []string{"", scope.project} {
		if policies[key].mode == "READ_ONLY" || slices.Contains(policies[key].DeniedActions, "inspect_servers") {
			return false, nil
		}
	}
	old := p.Targets[0]
	// readable already checked every source repository against both policy scopes.
	action := preparedProposal{Action: "initialize_component", ProjectID: scope.project, ServerIDs: []string{old.ID}, FailureTaskID: field(row, "task_id")}
	allowed, err := proposalVisible(action, policies, field(row, "role"), "", false)
	if err != nil || !allowed {
		return false, err
	}
	live, err := target()
	if err != nil {
		return false, err
	}
	return old.ID == live.ID && old.CredentialID == live.CredentialID && old.Nonce == live.Nonce &&
		old.Host == live.Host && old.Port == live.Port && old.Username == live.Username && old.Fingerprint == live.Fingerprint, nil
}

func (q *request) failureTarget(scope failureScope, plan string) (sshTarget, error) {
	var raw, legacy sql.NullString
	err := q.row(`select c.target_selection_json,c.target_id from service_environment_configs c
		join operation_plans p on p.id=? and p.enabled=1 where c.service_id=? and c.environment_id=?`,
		plan, scope.service, scope.environment).Scan(&raw, &legacy)
	if errors.Is(err, sql.ErrNoRows) {
		return sshTarget{}, nil
	}
	if err != nil {
		return sshTarget{}, err
	}
	var selection selectedHosts
	if raw.String != "" {
		if err := json.Unmarshal([]byte(raw.String), &selection); err != nil {
			return sshTarget{}, err
		}
	} else if legacy.String != "" {
		selection.DeploymentIDs = []string{legacy.String}
	}
	hosts, _, err := q.resolveSelection(selection)
	var denial *problem
	if errors.As(err, &denial) && denial.status < 500 {
		return sshTarget{}, nil
	}
	if err != nil || len(hosts) != 1 {
		return sshTarget{}, err
	}
	return hosts[0], nil
}
