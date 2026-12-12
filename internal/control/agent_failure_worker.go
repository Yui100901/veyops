package control

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

// Retain the existing incident states during a standalone handoff. An
// interrupted diagnosis or an expired approval must never redispatch a repair.
type failureOwner func(context.Context, *sql.Tx) error

type diagnosisClaim struct {
	id, revision, source string
	at                   int64
	model                chatConnection
	findings             []failureFinding
	metadata             object
}

const diagnosisTTL = 120000

func (a *API) AgentFailureSweep(owner failureOwner) func(context.Context, int64) error {
	return func(ctx context.Context, at int64) error {
		q := a.recoveryRequest(ctx)
		// Observe due work before taking the policy lock on an idle server.
		const due = ` from ai_failure_incidents i
			left join ai_action_proposals p on p.id=i.proposal_id
			left join tasks r on r.id=i.repair_task_id
			where (i.status='DIAGNOSING' and i.updated_at<=?)
			or (i.status='AWAITING_APPROVAL' and (p.id is null or p.status in ('EXPIRED','REJECTED')
				or (p.status='PENDING' and p.expires_at<=?) or (p.status='APPROVED' and p.confirmed_at<=?)))
			or (i.status='REPAIRING' and (r.id is null or r.status in ('SUCCESS','CANCELLED',` + failedTaskStates + `)))`
		args := []any{at - diagnosisTTL, at, at - diagnosisTTL}
		var ready bool
		if err := q.row("select exists(select 1"+due+" or i.status='PENDING')", args...).Scan(&ready); err != nil || !ready {
			return err
		}
		var claim diagnosisClaim
		_, err := q.jobTransaction(func() (any, error) {
			if err := q.graphLock(); err != nil {
				return nil, err
			}
			if err := owner(ctx, q.tx); err != nil {
				return nil, err
			}
			stale, err := q.rows(`select i.task_id,i.status,i.proposal_id,i.repair_task_id,r.status as outcome,r.task_type,r.idempotency_key,r.payload_json,p.status as proposal_status,p.task_id as approved_task,
			exists(select 1 from task_steps s where s.task_id=i.repair_task_id and s.step_key='postcheck-1' and s.status='SUCCESS' and s.exit_code=0) as checked`+due+" order by i.updated_at,i.task_id limit 20", args...)
			if err != nil {
				return nil, err
			}
			for _, row := range stale {
				if err := q.reconcileFailure(row, at); err != nil {
					return nil, err
				}
			}
			err = q.row(`update ai_failure_incidents set status='DIAGNOSING',updated_at=?,summary='正在分析失败阶段。'
				where task_id=(select task_id from ai_failure_incidents where status='PENDING' order by created_at,task_id limit 1)
				and status='PENDING' returning task_id,revision`, at).Scan(&claim.id, &claim.revision)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			claim.at = at
			if err := q.audit("ai.failure.diagnosing", "task", claim.id, nil); err != nil {
				return nil, err
			}
			return nil, claim.prepare(q)
		})
		if err != nil || claim.id == "" {
			return err
		}
		summary := claim.analyze(ctx, a, owner)
		var repair *agentRepair
		var verified bool
		if summary != "" {
			repair, verified, err = claim.probeRepair(ctx, q, owner)
			if err != nil {
				return err
			}
		}
		_, err = q.jobTransaction(func() (any, error) {
			if err := q.graphLock(); err != nil {
				return nil, err
			}
			if err := owner(ctx, q.tx); err != nil {
				return nil, err
			}
			allowed, err := claim.current(q)
			if err != nil {
				return nil, err
			}
			status := "ADVICE"
			if !allowed {
				status, summary = "MANUAL", "故障处理设置或执行权限已改变，请人工核查。"
				claim.findings = nil
			} else if summary == "" {
				status, summary = "MANUAL", "AI 模型不可用或诊断被中断，请根据已确认的故障分类人工核查。"
			}
			if status == "ADVICE" && repair != nil {
				fresh, err := q.repairCandidate(claim.id, repair.proposal, "DIAGNOSING")
				if err != nil {
					return nil, err
				}
				if fresh == nil || fresh.grant != repair.grant {
					status, summary = "MANUAL", "故障目标或提案授权已改变，请人工核查。"
				} else if !verified {
					status, summary = "MANUAL", "只读巡检未确认组件缺失或系统前提，请人工核查。"
				} else {
					return nil, fresh.propose(q, &claim, summary)
				}
			}
			if claim.findings == nil {
				claim.findings = []failureFinding{}
			}
			r, err := q.exec(`update ai_failure_incidents set status=?,summary=?,findings_json=?,updated_at=?
				where task_id=? and revision=? and status='DIAGNOSING' and updated_at=?`, status, summary, encode(claim.findings), now(), claim.id, claim.revision, claim.at)
			if err != nil {
				return nil, err
			}
			if n, err := r.RowsAffected(); err != nil || n == 0 {
				return nil, err
			}
			return nil, q.audit("ai.failure."+strings.ToLower(status), "task", claim.id, object{"findings": claim.findings})
		})
		return err
	}
}

func (q *request) reconcileFailure(row object, stamp int64) error {
	id := field(row, "task_id")
	status, summary, action := "MANUAL", "审批已结束或处理过程被中断，请人工核查。", "ai.failure.manual"
	details := object{}
	switch row["status"] {
	case "AWAITING_APPROVAL":
		if _, err := q.exec("update ai_action_proposals set status='EXPIRED' where id=? and status='PENDING' and expires_at<=?", row["proposal_id"], stamp); err != nil {
			return err
		}
	case "REPAIRING":
		// A successful exit alone is insufficient evidence. Bind the repair to
		// the originating proposal and require a successful component check.
		payload, _ := parseObject(row["payload_json"])
		verified := row["outcome"] == "SUCCESS" && row["task_type"] == "OPERATION_PLAN" && row["proposal_status"] == "APPROVED" && row["approved_task"] == row["repair_task_id"] &&
			row["idempotency_key"] == "ai-repair:"+id && at(payload, "aiRepair", "taskId") == id && at(payload, "aiRepair", "proposalId") == row["proposal_id"] &&
			(row["checked"] == true || row["checked"] == int64(1))
		if verified && at(payload, "aiRepair", "kind") == repairKind {
			verified = q.verifyRepairBindings(field(row, "repair_task_id"), id, field(row, "proposal_id"), field(row, "payload_json")) == nil
			if verified {
				var count, accepted int
				err := q.row(`select count(*),coalesce(sum(case when s.status='SUCCESS' and s.exit_code=0 and x.status='SUCCESS' then 1 else 0 end),0)
					from task_steps s left join task_targets x on x.id=s.task_target_id and x.task_id=s.task_id where s.task_id=?`, row["repair_task_id"]).Scan(&count, &accepted)
				if err != nil {
					return err
				}
				verified = count == len(items(payload["steps"])) && accepted == count
			}
		}
		if verified {
			status, summary = "VERIFIED", "内置修复方案及其组件验证步骤均已成功，可重新运行原流水线。"
		} else {
			summary = "修复或组件验证未成功，已达到本次故障的一次修复上限，请人工核查。"
		}
		action = "ai.failure.verify"
		details = object{"repairTaskId": row["repair_task_id"], "verified": verified}
	}
	r, err := q.exec("update ai_failure_incidents set status=?,summary=?,updated_at=? where task_id=? and status=?", status, summary, stamp, id, row["status"])
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return err
	}
	return q.audit(action, "task", id, details)
}

func (c *diagnosisClaim) sourceKey(q *request) (string, error) {
	var kind, raw, role, user, project, status, service, environment string
	err := q.row(`select t.task_type,t.payload_json,t.created_by,u.role,t.project_id,t.status,i.service_id,i.environment_id
	from ai_failure_incidents i join tasks t on t.id=i.task_id and (t.task_type='GRAPH_MODULE' or (t.service_id=i.service_id and t.environment_id=i.environment_id))
	join users u on u.id=t.created_by and u.status='ACTIVE' and u.must_change_password=0 and u.role in ('ADMIN','OPERATOR')
	join ai_failure_settings s on s.service_id=i.service_id and s.environment_id=i.environment_id and s.revision=i.revision and s.enabled=1
	join projects p on p.id=t.project_id and p.deleted_at is null
	join services v on v.id=i.service_id and v.project_id=p.id and v.archived_at is null
	join environments e on e.id=i.environment_id and e.project_id=p.id and e.archived_at is null
	where i.task_id=? and i.revision=? and i.status='DIAGNOSING' and i.updated_at=? and t.task_type in ('PIPELINE','IMAGE_REBUILD','GRAPH_MODULE') and t.deleted_at is null and t.status in ('FAILED','PARTIAL_FAILED')`, c.id, c.revision, c.at).Scan(&kind, &raw, &user, &role, &project, &status, &service, &environment)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	payload, ok, err := q.loadFailurePayload(c.id, project, kind, raw)
	if err != nil {
		return "", err
	}
	if !ok || payload.Pipeline.ServiceID != service || payload.Pipeline.EnvironmentID != environment {
		return "", nil
	}
	scopes, err := q.proposalScopes()
	if err != nil || !payload.readable(project, scopes) {
		return "", err
	}
	return selectionHash([]string{kind, raw, encode(payload.repos), user, role, project, status, service, environment}), nil
}

func (c *diagnosisClaim) prepare(q *request) error {
	key, err := c.sourceKey(q)
	if err != nil || key == "" {
		return err
	}
	c.source = key
	diagnosis, err := q.deploymentDiagnosis(c.id)
	if err != nil {
		var unavailable *problem
		if errors.As(err, &unavailable) {
			return nil
		}
		return err
	}
	c.findings = diagnosis["findings"].([]failureFinding)
	codes := []string{}
	for _, f := range c.findings {
		codes = append(codes, f.Code)
	}
	c.metadata = object{"status": diagnosis["status"], "steps": diagnosis["failedSteps"], "findings": codes}
	conn, err := q.chatConnection()
	if err != nil {
		var unavailable *problem
		if errors.As(err, &unavailable) {
			return nil
		}
		return err
	}
	c.model = conn
	return nil
}

func (c *diagnosisClaim) current(q *request) (bool, error) {
	if c.source == "" || now() >= c.at+diagnosisTTL {
		return false, nil
	}
	key, err := c.sourceKey(q)
	if err != nil || key != c.source {
		return false, err
	}
	if c.model.ID == "" {
		return true, nil
	}
	conn, err := q.chatConnection()
	var unavailable *problem
	if errors.As(err, &unavailable) {
		return false, nil
	}
	return conn == c.model, err
}

func (c *diagnosisClaim) analyze(ctx context.Context, a *API, owner failureOwner) string {
	if c.model.ID == "" || c.metadata == nil {
		return ""
	}
	keys, err := a.Vault.Open(c.model.Envelope)
	if err != nil || keys["apiKey"] == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(min(15, c.model.Timeout))*time.Second)
	defer cancel()
	verify := func(ctx context.Context) error {
		q := a.recoveryRequest(ctx)
		_, err := q.jobTransaction(func() (any, error) {
			if err := owner(ctx, q.tx); err != nil {
				return nil, err
			}
			ok, err := c.current(q)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, reject(409, "诊断授权已变更")
			}
			return nil, nil
		})
		return err
	}
	reply, err := callAgentModel(ctx, agentPrompt{endpoint: c.model.Endpoint, model: c.model.Model, key: keys["apiKey"], verify: verify, messages: []object{
		{"role": "system", "content": "根据已确认的故障分类、阶段和退出码，用中文概括故障及只读核查建议。未知原因应明确标为未知，不得提供命令、索取凭据或宣称已经修复。只返回 JSON 对象，包含 summary 字符串与 failedPhase 字段，后者只能为 steps 中的有效失败阶段 key 或 null。"},
		{"role": "user", "content": encode(c.metadata)},
	}})
	if err != nil || len(reply.Calls) > 0 || len(reply.Text) > 32<<10 {
		return ""
	}
	body, err := parseObject(reply.Text)
	if err != nil {
		return ""
	}
	summary := strings.Join(strings.Fields(field(body, "summary")), " ")
	if !validText(summary, 1, 600) || privateCommandText.MatchString(summary) || secretAssignment.MatchString(summary) {
		return ""
	}
	if body["failedPhase"] != nil {
		phase := field(body, "failedPhase")
		if phase == "UNKNOWN" || !slices.ContainsFunc(c.metadata["steps"].([]object), func(s object) bool { return s["key"] == phase }) {
			return ""
		}
	}
	return summary
}
