package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/tasklog"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
)

const repairKind = "go-repair-v1"

var missingExecutable = regexp.MustCompile(`(?i)\b(node|npm|nginx|docker):\s*(?:command )?not found\b|command not found:\s*(node|npm|nginx|docker)\b`)

func failedTool(log, component string) string {
	switch component {
	case "compose":
		if strings.Contains(log, "目标主机无法执行 docker compose") || strings.Contains(log, "docker: 'compose' is not a docker command") {
			return "compose"
		}
	case "docker":
		if strings.Contains(log, "目标主机找不到 Docker CLI") {
			return "docker"
		}
	}
	for _, match := range missingExecutable.FindAllStringSubmatch(log, -1) {
		tool := strings.ToLower(match[1] + match[2])
		if tool == component || component == "node" && tool == "npm" {
			return tool
		}
	}
	return ""
}

type agentRepair struct {
	source, proposal, actor, role, component, tool, version, name string
	scope                                                         failureScope
	target                                                        sshTarget
	automatic                                                     bool
	prepared, preview                                             object
	grant                                                         string
	steps                                                         []any
}

// Automatic execution is opt-in. Each configured policy must authorize the
// exact host and full control. No implicit policy grants automatic dispatch.
func automaticRepair(scopes map[string]proposalScope, project, host, role string) bool {
	granted := false
	for _, key := range []string{"", project} {
		s, ok := scopes[key]
		if !ok {
			continue
		}
		if s.mode != "FULL_CONTROL" || !slices.Contains(s.ServerIDs, host) || slices.Contains(s.RequireConfirmActions, "initialize_component") {
			return false
		}
		for _, rule := range s.ActionRules {
			if rule.Action == "initialize_component" && (rule.Role == "" || rule.Role == role) && (rule.ServerID == "" || rule.ServerID == host) && rule.MinimumTargets <= 1 {
				return false
			}
		}
		granted = true
	}
	return granted
}

func (r *agentRepair) verifiedFacts(facts object) bool {
	if facts["probeComplete"] != "1" || facts["uid"] != "0" || (facts["os"] != "debian" && facts["os"] != "ubuntu") ||
		facts["apt-get"] != "available" || facts["packageActivity"] == "busy" || facts[r.tool] != nil {
		return false
	}
	switch r.component {
	case "docker", "nginx":
		return facts["init"] == "systemd" && facts["systemctl"] == "available" &&
			(r.component != "docker" || facts["dockerDaemon"] != "available") && (r.component != "nginx" || facts["nginxActive"] != "available")
	case "compose":
		return facts["docker"] == "available"
	case "node":
		return true
	}
	return false
}

// Repeat the missing-executable and platform checks on the admitted host before
// the first write. Both the guards and the installer are fixed, reviewed code.
func repairPreflight(tool string) string {
	check := map[string]string{
		"node": "! command -v node", "npm": "! command -v npm",
		"node-or-npm": "(! command -v node || ! command -v npm)",
		"docker":      `test "$(cat /proc/1/comm)" = systemd && ! command -v docker && test ! -S /var/run/docker.sock`,
		"nginx":       `test "$(cat /proc/1/comm)" = systemd && ! command -v nginx && ! systemctl is-active --quiet nginx`,
		"compose":     `command -v docker && ! docker compose version && ! command -v docker-compose`,
	}[tool]
	return `test "$(id -u)" = 0 && command -v apt-get &&
grep -Eq '^ID="?(debian|ubuntu)"?$' /etc/os-release &&
processes=$(ps -eo comm=) &&
! printf '%s\n' "$processes" | grep -Eq '^[[:space:]]*(apt|apt-get|dpkg)$' &&
` + check
}

func (q *request) repairPlan(r *agentRepair) error {
	id := failurePlans[r.component]
	v, err := q.planVersion(id, 1)
	if err != nil {
		return err
	}
	var presets []any
	if err = json.Unmarshal(operationPresets, &presets); err != nil {
		return err
	}
	preset := findObject(presets, "id", id)
	delete(preset, "id")
	if preset == nil || v["current_version"] != int64(1) || encode(v["definition"]) != encode(preset) {
		return reject(409, "内置方案版本或内容已变化")
	}
	r.version, r.name = field(v, "id"), field(preset, "name")
	r.steps = append([]any{object{"key": "verify-missing", "name": "复核系统与缺失组件", "timeout": 30, "command": repairPreflight(r.tool), "failurePolicy": "STOP"}}, planSteps(preset)...)
	for i, step := range r.steps {
		if at(step, "key") == nil {
			obj(step)["key"] = fmt.Sprintf("install-%d", i)
		}
	}
	return nil
}

func (q *request) repairCandidate(source, proposal, stage string) (*agentRepair, error) {
	rows, err := q.rows(`select i.service_id,i.environment_id,i.revision,i.proposal_id,s.component,t.project_id,t.task_type,t.created_by,
		t.payload_json,t.log_file_key,u.role,u.status as actor_status,u.must_change_password
		from ai_failure_incidents i join tasks t on t.id=i.task_id
		join users u on u.id=t.created_by and u.status='ACTIVE' and not exists(select 1 from system_settings where key='access:user:'||u.id) and u.must_change_password=0 and u.role in ('ADMIN','OPERATOR')
		join ai_failure_settings s on s.service_id=i.service_id and s.environment_id=i.environment_id and s.revision=i.revision and s.enabled=1
		join projects p on p.id=t.project_id and p.deleted_at is null
		join services v on v.id=i.service_id and v.project_id=p.id and v.archived_at is null
		join environments e on e.id=i.environment_id and e.project_id=p.id and e.archived_at is null
		where i.task_id=? and i.status=? and t.status='FAILED' and t.deleted_at is null and t.origin='USER'
		and (t.task_type='GRAPH_MODULE' or (t.task_type='PIPELINE' and t.service_id=i.service_id and t.environment_id=i.environment_id))
		and (select count(*) from task_targets where task_id=t.id)=1
		and not exists(select 1 from task_steps f where f.task_id=t.id and f.status in ('NEEDS_ATTENTION','TIMED_OUT','PARTIAL_FAILED','RUNNING'))`, source, stage)
	if err != nil || len(rows) != 1 {
		return nil, err
	}
	row := rows[0]
	if stage == "DIAGNOSING" && row["proposal_id"] != nil || stage != "DIAGNOSING" && row["proposal_id"] != proposal {
		return nil, nil
	}
	row["proposal_id"], row["task_id"] = proposal, source
	scope := failureScope{field(row, "project_id"), field(row, "service_id"), field(row, "environment_id")}
	r := &agentRepair{source: source, proposal: proposal, scope: scope, actor: field(row, "created_by"), role: field(row, "role"), component: field(row, "component")}
	if failurePlans[r.component] == "" {
		return nil, nil
	}
	p, ok, err := q.loadFailurePayload(source, scope.project, field(row, "task_type"), field(row, "payload_json"))
	if err != nil || !ok || len(p.Targets) != 1 || p.Pipeline.Mode != "DEPLOY_ARTIFACT" && p.Pipeline.Definition.BuildLocation != "TARGET" {
		return nil, err
	}
	scopes, err := q.proposalScopes()
	if err != nil || !p.readable(scope.project, scopes) || scopes[""].mode == "READ_ONLY" || scopes[scope.project].mode == "READ_ONLY" {
		return nil, err
	}
	allowed, err := p.approvable(scope, row, scopes, func() (sshTarget, error) {
		r.target, err = q.failureTarget(scope, failurePlans[r.component])
		return r.target, err
	})
	if err != nil || !allowed {
		return nil, err
	}
	// A background SSH probe needs the same host opt-in as other
	// unattended inspections. Revocation also stops any pending repair.
	var authorized bool
	if err = q.row(`select exists(select 1 from servers where id=? and is_active=1 and credential_id=?
		and automatic_execution_credential_nonce=? and host_key_fingerprint=?)`,
		r.target.ID, r.target.CredentialID, r.target.Nonce, r.target.Fingerprint).Scan(&authorized); err != nil || !authorized {
		return nil, err
	}
	if row["task_type"] == "GRAPH_MODULE" {
		if err = taskworker.CheckGraphAutomation(q.Context(), q.tx, p.GraphCommand.RunID); errors.Is(err, taskworker.ErrLease) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
	}
	var failed bool
	if err = q.row(`select exists(select 1 from task_targets x join task_steps f on f.task_target_id=x.id and f.task_id=x.task_id
		where x.task_id=? and x.server_id=? and x.status='FAILED' and f.status='FAILED')`, source, r.target.ID).Scan(&failed); err != nil || !failed {
		return nil, err
	}
	evidence, err := tasklog.Tail(taskLogDir(), field(row, "log_file_key"))
	if err != nil {
		return nil, nil
	}
	r.tool = failedTool(evidence, r.component)
	findings := diagnoseFailure("FAILED", evidence, false)
	if r.tool == "" || len(findings) != 1 || findings[0].Code != "MISSING_TOOL" {
		return nil, nil
	}
	if err = q.repairPlan(r); err != nil {
		var unavailable *problem
		if errors.As(err, &unavailable) {
			return nil, nil
		}
		return nil, err
	}
	policies, err := q.rows(`select mode,scope_json,scope_key,updated_at,
		(select count(*) from ai_policy_rules x where x.policy_id=p.id) as unknown_rules
		from ai_permission_policies p where scope_key='system' or project_id=? order by scope_key`, scope.project)
	if err != nil {
		return nil, err
	}
	for _, policy := range policies {
		body, e := parseObject(policy["scope_json"])
		if e != nil || policy["unknown_rules"] != int64(0) || !known(body, "serverIds", "projectIds", "repositoryIds", "approvedPipelineHashes", "allowedActions", "deniedActions", "requireConfirmActions", "actionRules") {
			return nil, nil
		}
		body["mode"] = policy["mode"]
		if validateAgentPolicy(body) != nil {
			return nil, nil
		}
	}
	r.automatic = automaticRepair(scopes, scope.project, r.target.ID, r.role)
	ids := []string{r.target.ID}
	r.prepared = object{"action": "initialize_component", "projectId": scope.project, "serverIds": ids, "sourceRepositoryIds": p.repos, "failureTaskId": source,
		"payload": object{"component": r.component, "serverIds": ids}}
	r.preview = object{"component": r.component, "sourceTaskId": source, "serviceId": scope.service, "environmentId": scope.environment,
		"planId": failurePlans[r.component], "version": 1, "summary": r.name, "name": r.name, "targets": []object{{"id": r.target.ID, "name": r.target.Name}}, "targetCount": 1, "steps": r.steps}
	r.grant = encode(object{"kind": repairKind, "digest": selectionHash([]any{source, proposal, r.actor, r.role, row["revision"], row["payload_json"], r.version, r.target, r.automatic, r.prepared, r.preview, policies, evidence})})
	return r, nil
}

func (c *diagnosisClaim) probeRepair(ctx context.Context, q *request, owner failureOwner) (*agentRepair, bool, error) {
	if len(c.findings) != 1 || c.findings[0].Code != "MISSING_TOOL" {
		return nil, false, nil
	}
	var candidate *agentRepair
	_, err := q.jobTransaction(func() (any, error) {
		if err := owner(ctx, q.tx); err != nil {
			return nil, err
		}
		ok, err := c.current(q)
		if err != nil || !ok {
			return nil, err
		}
		candidate, err = q.repairCandidate(c.id, uuid.NewString(), "DIAGNOSING")
		return nil, err
	})
	if err != nil || candidate == nil {
		return nil, false, err
	}
	report := q.inspectAgentHost(candidate.target)
	return candidate, candidate.verifiedFacts(obj(report["facts"])), nil
}

func (r *agentRepair) propose(q *request, c *diagnosisClaim, summary string) error {
	stamp := now()
	_, err := q.exec(`insert into ai_action_proposals(id,created_by,action_type,payload_json,preview_json,risk_level,policy_snapshot_json,status,expires_at,created_at)
		values(?,?,'initialize_component',?,?,'HIGH',?,'PENDING',?,?)`, r.proposal, r.actor, encode(r.prepared), encode(r.preview), r.grant, stamp+(15*time.Minute).Milliseconds(), stamp)
	if err != nil {
		return err
	}
	var id string
	err = q.row(`update ai_failure_incidents set status='AWAITING_APPROVAL',proposal_id=?,summary=?,findings_json=?,updated_at=?
		where task_id=? and revision=? and status='DIAGNOSING' and updated_at=? and proposal_id is null returning task_id`,
		r.proposal, summary, encode(c.findings), stamp, c.id, c.revision, c.at).Scan(&id)
	if err != nil {
		return err
	}
	if err = q.audit("ai.proposal.create", "ai_proposal", r.proposal, object{"action": "initialize_component", "sourceTaskId": r.source}); err != nil {
		return err
	}
	if err = q.audit("ai.failure.awaiting_approval", "task", c.id, object{"proposalId": r.proposal}); err != nil {
		return err
	}
	if r.automatic {
		q.user.ID, q.user.Role = r.actor, r.role
		_, err = r.enqueue(q)
	}
	return err
}
