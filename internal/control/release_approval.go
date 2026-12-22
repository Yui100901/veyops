package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const releaseRequestPrefix = "release-request:"
const noIndependentReviewer = "该目标暂无申请人以外的合格审批人，请联系管理员核对审批人状态和目标权限。"

// Only this projection is returned to browsers. The replay body is encrypted
// separately from the review metadata and never copied into audit details.
type approvalView struct {
	Operation            object              `json:"operation,omitempty"`
	Scene                object              `json:"scene,omitempty"`
	HandledByMe          bool                `json:"handledByMe,omitempty"`
	BlockedReason        string              `json:"blockedReason,omitempty"`
	Result               *deploymentResult   `json:"result,omitempty"`
	Baseline             *runledger.Baseline `json:"baseline,omitempty"`
	StaleReason          string              `json:"staleReason,omitempty"`
	ChangedByRun         string              `json:"changedByRun,omitempty"`
	RuntimeInputs        []any               `json:"runtimeInputs,omitempty"`
	ArtifactFingerprints []string            `json:"artifactFingerprints,omitempty"`
	ID                   string              `json:"id"`
	EnvironmentID        string              `json:"environmentId"`
	EnvironmentName      string              `json:"environmentName"`
	ProjectID            string              `json:"projectId"`
	ProjectName          string              `json:"projectName"`
	ServerID             string              `json:"serverId"`
	ServerName           string              `json:"serverName"`
	FlowID               string              `json:"flowId"`
	FlowName             string              `json:"flowName"`
	Version              int64               `json:"version"`
	ConfigurationHash    string              `json:"configurationHash"`
	Steps                []string            `json:"steps"`
	ArtifactIDs          []string            `json:"artifactIds,omitempty"`
	CommitSHAs           []string            `json:"commitShas,omitempty"`
	RequesterID          string              `json:"requesterId"`
	RequesterName        string              `json:"requesterName"`
	CreatedAt            int64               `json:"createdAt"`
	ExpiresAt            int64               `json:"expiresAt"`
	Status               string              `json:"status"`
	Reason               string              `json:"reason"`
	Comment              string              `json:"comment,omitempty"`
	ReviewerName         string              `json:"reviewerName,omitempty"`
	ReviewedAt           int64               `json:"reviewedAt,omitempty"`
	RunID                string              `json:"runId,omitempty"`
	CanReadRun           bool                `json:"canReadRun,omitempty"`
	CanReview            bool                `json:"canReview"`
	CanExecute           bool                `json:"canExecute"`
	CanWithdraw          bool                `json:"canWithdraw"`
}

type releaseRequest struct {
	Delivery *runledger.Delivery `json:"delivery,omitempty"`
	approvalView
	ReviewerID          string `json:"reviewerId,omitempty"`
	ReviewerRevision    string `json:"reviewerRevision,omitempty"`
	RequesterRevision   string `json:"requesterRevision"`
	PolicyRevision      string `json:"policyRevision"`
	EnvironmentRevision string `json:"environmentRevision"`
	RequestHash         string `json:"requestHash"`
	SealedInput         string `json:"sealedInput,omitempty"`
}

func (a *API) releaseApprovalRoutes(r chi.Router) {
	a.route(r, "POST", "access/deployments/{run}/reconcile", 200, admin, (*request).reconcileDeployment)
	a.route(r, "GET", "access/deployments/unknown", 200, admin, (*request).unknownDeployments)
	a.route(r, "GET", "access/approvals", 200, signed, signedSnapshot((*request).listReleaseRequests))
	a.direct(r, "POST", "access/approvals", 201, operator, (*request).requestRelease)
	a.route(r, "POST", "access/approvals/{id}/decision", 200, operator, (*request).decideRelease)
	a.route(r, "POST", "access/approvals/{id}/withdraw", 200, operator, (*request).withdrawRelease)
	a.direct(r, "POST", "access/approvals/{id}/execute", 201, operator, (*request).executeRelease)
}

func (q *request) releaseRequestByID(id string) (releaseRequest, error) {
	var raw string
	var r releaseRequest
	err := q.row("select value_json from system_settings where key=?", releaseRequestPrefix+id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return r, reject(404, "发布申请不存在")
	}
	if err != nil {
		return r, err
	}
	if json.Unmarshal([]byte(raw), &r) != nil || r.ID != id {
		return r, reject(409, "发布申请记录无效")
	}
	return r, nil
}

func (q *request) recordRelease(r releaseRequest, action string) (any, error) {
	if r.Status != "PENDING" && r.Status != "APPROVED" {
		r.SealedInput = ""
	}
	if err := q.storeResourceRecord(releaseRequestPrefix+r.ID, r); err != nil {
		return nil, err
	}
	details := object{"environmentId": r.EnvironmentID, "projectId": r.ProjectID, "flowId": r.FlowID, "version": r.Version,
		"serverId": r.ServerID, "configurationHash": r.ConfigurationHash, "requesterId": r.RequesterID, "reviewerId": r.ReviewerID, "runId": r.RunID, "baseline": r.Baseline, "artifactIds": r.ArtifactIDs, "staleReason": r.StaleReason, "changedByRun": r.ChangedByRun}
	return object{"id": r.ID, "status": r.Status}, q.audit(action, "release-approval", r.ID, details)
}

func (r releaseRequest) visibleTo(scope resourceScope) bool {
	return !scope.Restricted || slices.Contains(scope.ProjectIDs, r.ProjectID) &&
		slices.Contains(scope.EnvironmentIDs, r.EnvironmentID) && slices.Contains(scope.ServerIDs, r.ServerID)
}

// A reviewer never needs the right to run this environment. Acquire the
// other actor's row without waiting on another session holding the graph
// lock. A simultaneous account change forces a fresh check on retry.
func (q *request) releaseActorRevision(id string, r releaseRequest, run, lock bool) (string, error) {
	suffix := ""
	if lock && q.api.Database.Dialect == "postgres" && id != q.user.ID {
		suffix = " for share skip locked"
	}
	var role string
	var updated int64
	err := q.row("select role,updated_at from users where id=? and status='ACTIVE' and must_change_password=0 and role in ('ADMIN','OPERATOR')"+suffix, id).Scan(&role, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	scope, err := q.resourceScopeFor(id)
	if err != nil {
		return "", err
	}
	if !r.visibleTo(scope) || run && scope.Restricted && !slices.Contains(scope.RunEnvironmentIDs, r.EnvironmentID) {
		return "", nil
	}
	return selectionHash([]any{id, role, updated, scope.Revision}), nil
}

func (q *request) hasIndependentReviewer(r releaseRequest, p releaseProtection) (bool, error) {
	for _, id := range p.ApproverIDs {
		if id == r.RequesterID {
			continue
		}
		rev, err := q.releaseActorRevision(id, r, false, false)
		if err != nil {
			return false, err
		}
		if rev != "" {
			return true, nil
		}
	}
	return false, nil
}

// The reviewer recorded on an old decision is independent of the current
// policy revision. It never grants read access outside the live environment.
func (r releaseRequest) visibleIn(scope resourceScope, catalog resourceCatalog) bool {
	if !scope.Restricted {
		return true
	}
	if !r.visibleTo(scope) {
		return false
	}
	for _, env := range catalog.Environments {
		if env.ID == r.EnvironmentID && env.ProjectID == r.ProjectID && slices.Contains(env.FlowIDs, r.FlowID) && slices.Contains(env.ServerIDs, r.ServerID) {
			return true
		}
	}
	return false
}

func (r releaseRequest) state(p releaseProtection) string {
	if r.Status != "PENDING" && r.Status != "APPROVED" {
		return r.Status
	}
	if r.ExpiresAt <= now() {
		return "EXPIRED"
	}
	if p.EnvironmentID != r.EnvironmentID || p.Revision != r.PolicyRevision {
		return "STALE"
	}
	return r.Status
}

// Keep the inbox consistent with current grants and publication without
// resolving repositories, opening credentials or probing remote machines.
// Admission still recomputes the full plan under the graph lock.
func (q *request) displayReleaseState(r releaseRequest, p releaseProtection) (string, error) {
	status := r.state(p)
	if status != "PENDING" && status != "APPROVED" {
		return status, nil
	}
	if err := r.Delivery.Check(q.Context(), q.db()); err != nil {
		if errors.Is(err, runledger.ErrGrant) {
			return "STALE", nil
		}
		return "", err
	}
	if err := q.checkBaseline(r); err != nil {
		if isBaselineConflict(err) {
			return "STALE", nil
		}
		return "", err
	}
	requester, err := q.releaseActorRevision(r.RequesterID, r, true, false)
	if err != nil {
		return "", err
	}
	if requester == "" || requester != r.RequesterRevision {
		return "STALE", nil
	}
	if status == "APPROVED" {
		reviewer, err := q.releaseActorRevision(r.ReviewerID, r, false, false)
		if err != nil {
			return "", err
		}
		if reviewer == "" || reviewer != r.ReviewerRevision || !slices.Contains(p.ApproverIDs, r.ReviewerID) {
			return "STALE", nil
		}
	}
	var current bool
	err = q.row(`select exists(select 1 from projects p join execution_graphs g on g.project_id=p.id
		join execution_graph_versions v on v.graph_id=g.id and (v.version=g.published_version or ?)
		join servers s on s.id=? and s.is_active=1
		where p.id=? and p.deleted_at is null and v.version=? and v.retired_at is null)`,
		r.Operation != nil, r.ServerID, r.ProjectID, r.Version).Scan(&current)
	if err != nil {
		return "", err
	}
	if !current || r.Operation != nil && !q.currentOperationRelease(r) {
		return "STALE", nil
	}
	if status == "PENDING" {
		eligible, err := q.hasIndependentReviewer(r, p)
		if err != nil {
			return "", err
		}
		if !eligible {
			return "BLOCKED", nil
		}
	}
	return status, nil
}

func (q *request) listReleaseRequests() (any, error) {
	scope, err := q.resourceScopeFor(q.user.ID)
	if err != nil {
		return nil, err
	}
	var catalog resourceCatalog
	if scope.Restricted {
		catalog, err = q.resourceCatalog(scope)
		if err != nil {
			return nil, err
		}
		scope = catalog.effectiveScope(scope, q.user.Role)
	}
	policies, err := q.releaseProtections()
	if err != nil {
		return nil, err
	}
	byID := map[string]releaseProtection{}
	for _, p := range policies {
		byID[p.EnvironmentID] = p
	}
	projection := "json_remove(value_json,'$.sealedInput')"
	if q.api.Database.Dialect == "postgres" {
		projection = "(value_json::jsonb - 'sealedInput')::text"
	}
	rows, err := q.rows("select key,"+projection+" as value_json from system_settings where key like ? order by updated_at desc,key", releaseRequestPrefix+"%")
	if err != nil {
		return nil, err
	}
	out := make([]approvalView, 0)
	for _, row := range rows {
		var r releaseRequest
		if json.Unmarshal([]byte(field(row, "value_json")), &r) != nil || releaseRequestPrefix+r.ID != row["key"] {
			return nil, reject(409, "发布申请记录无效")
		}
		p := byID[r.EnvironmentID]
		own := q.user.ID == r.RequesterID
		handled := !own && r.ReviewerID == q.user.ID && r.ReviewedAt > 0
		reviewer := !own && r.Status == "PENDING" && p.Revision == r.PolicyRevision && q.user.Role != "VIEWER" && slices.Contains(p.ApproverIDs, q.user.ID)
		if !r.visibleIn(scope, catalog) || !own && !reviewer && !handled && q.user.Role != "ADMIN" {
			continue
		}
		v := r.approvalView
		v.HandledByMe = handled
		v.Status, err = q.displayReleaseState(r, p)
		if err != nil {
			return nil, err
		}
		if v.Status == "BLOCKED" {
			v.BlockedReason = noIndependentReviewer
		}
		if v.Status == "STALE" && v.StaleReason == "" {
			v.StaleReason = "发布版本、保护策略或授权已变化，请重新预览并申请"
			if err := q.checkBaseline(r); isBaselineConflict(err) {
				v.StaleReason = err.Error()
			}
		}
		v.Result, err = q.approvalResult(r)
		if err != nil {
			return nil, err
		}
		v.CanReadRun = r.RunID != "" && (!scope.Restricted || own || r.ReviewerID == q.user.ID || slices.Contains(scope.HistoryEnvironmentIDs, r.EnvironmentID))
		v.CanReview = reviewer && v.Status == "PENDING"
		v.CanWithdraw = own && q.user.Role != "VIEWER" && (v.Status == "PENDING" || v.Status == "APPROVED" || v.Status == "BLOCKED")
		v.CanExecute = own && q.user.Role != "VIEWER" && v.Status == "APPROVED" && (!scope.Restricted || slices.Contains(scope.RunEnvironmentIDs, r.EnvironmentID))
		out = append(out, v)
	}
	return object{"items": out}, nil
}

func releaseNote(b object, key string, required bool) (string, error) {
	s, ok := b[key].(string)
	s = strings.TrimSpace(s)
	if !ok && b[key] != nil || required && s == "" || !validText(s, 0, 500) ||
		privateCommandText.MatchString(s) || secretAssignment.MatchString(s) || redactLogText(s, nil) != s {
		return "", reject(400, "请提供不超过 500 字的说明，勿填写凭据或令牌")
	}
	return s, nil
}

func (r *releaseRequest) captureSources(snapshot object) {
	r.Delivery, _ = snapshot["delivery"].(*runledger.Delivery)
	plan := obj(snapshot["simplified"])
	if s := obj(plan["scene"]); s != nil {
		r.Scene = selectFields(s, "id", "name", "revision")
	}
	r.RuntimeInputs = items(at(plan, "environment", "runtimeInputs"))
	for _, item := range items(plan["sources"]) {
		if sha := field(obj(at(item, "source")), "commitSha"); objectID.MatchString(sha) {
			r.CommitSHAs = append(r.CommitSHAs, sha)
		}
	}
	for _, item := range append(slices.Clone(items(plan["artifactInputs"])), plan["workspaceSource"]) {
		if id := field(obj(item), "artifactId"); buildFilterID(id) {
			r.ArtifactIDs = append(r.ArtifactIDs, id)
			if fingerprint := field(obj(item), "fingerprint"); fingerprint != "" {
				r.ArtifactFingerprints = append(r.ArtifactFingerprints, fingerprint)
			}
		}
	}
}

func (q *request) requestRelease() (any, error) {
	if q.api.SharedGraph != nil || q.api.Vault == nil {
		return nil, controlRunUnavailable()
	}
	b, err := q.body("environmentId", "flowId", "serverId", "version", "inputs", "idempotencyKey", "expectedConfigurationHash", "reason")
	if err != nil {
		return nil, err
	}
	reason, err := releaseNote(b, "reason", true)
	if err != nil {
		return nil, err
	}
	in, err := parseScopedRun(b, true)
	if err != nil {
		return nil, err
	}
	hash := selectionHash([]string{in.hash, reason})
	return q.graphGitTransaction(&in.graphStart, true, func(q *request) (any, error) {
		env, _, err := q.checkRunAccess(q.user.ID, in.environmentID, in.flowID, in.serverID)
		if err != nil {
			return nil, err
		}
		in.project = env.ProjectID
		if err := q.lockRunProject(in.project); err != nil {
			return nil, err
		}
		env, _, err = q.checkRunAccess(q.user.ID, in.environmentID, in.flowID, in.serverID)
		if err != nil {
			return nil, err
		}
		return q.newRelease(in, env, hash, reason, string(q.raw))
	})
}

// The same independent review and applicant checks apply to a project
// operation. Only server-generated sealed input may include a parent binding.
func (q *request) newRelease(in *scopedRun, env releaseEnvironment, hash, reason, raw string) (any, error) {
	if q.api.SharedGraph != nil || q.api.Vault == nil {
		return nil, controlRunUnavailable()
	}
	p, err := q.protectionFor(env.ID)
	if err != nil {
		return nil, err
	}
	// Persist a pointer independent of the mutable state of an application.
	key := "release-submit:" + selectionHash([]string{q.user.ID, in.key})
	var prior string
	err = q.row("select value_json from system_settings where key=?", key).Scan(&prior)
	if err == nil {
		var id string
		if json.Unmarshal([]byte(prior), &id) != nil {
			return nil, reject(409, "提交记录无效")
		}
		r, err := q.releaseRequestByID(id)
		if err != nil {
			return nil, err
		}
		if r.RequesterID != q.user.ID || r.RequestHash != hash {
			return nil, reject(409, "提交标识已用于其他发布申请")
		}
		status, err := q.displayReleaseState(r, p)
		return object{"id": r.ID, "status": status}, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if p.EnvironmentID == "" {
		return nil, reject(409, "环境未配置发布保护，请重新预览")
	}
	plan, preview, err := q.scopedPlan(in, true)
	if err != nil {
		return nil, err
	}
	if in.expected != preview["configurationHash"] {
		return nil, reject(409, "发布计划已变化，请重新预览")
	}
	t := now()
	r := releaseRequest{approvalView: approvalView{
		ID: uuid.NewString(), EnvironmentID: env.ID, EnvironmentName: env.Name, ProjectID: env.ProjectID,
		ServerID: in.serverID, FlowID: in.flowID, FlowName: field(plan.flow, "name"), Version: in.version,
		ConfigurationHash: in.expected, Steps: preview["steps"].([]string), RequesterID: q.user.ID, RequesterName: q.user.Username,
		CreatedAt: t, ExpiresAt: t + (24 * time.Hour).Milliseconds(), Status: "PENDING", Reason: reason},
		EnvironmentRevision: env.Revision, PolicyRevision: p.Revision, RequestHash: hash}
	r.Baseline, _ = preview["baseline"].(*runledger.Baseline)
	r.captureSources(plan.snapshot)
	if in.operation != nil {
		r.Operation = in.operation.public()
		if in.operation.Deadline > 0 {
			r.ExpiresAt = min(r.ExpiresAt, in.operation.Deadline)
		}
	}
	if err = q.row("select p.name,s.name from projects p cross join servers s where p.id=? and s.id=?", r.ProjectID, r.ServerID).Scan(&r.ProjectName, &r.ServerName); err != nil {
		return nil, err
	}
	r.RequesterRevision, err = q.releaseActorRevision(q.user.ID, r, true, true)
	if err != nil {
		return nil, err
	}
	if r.RequesterRevision == "" {
		return nil, reject(403, "当前账号无权申请发布")
	}
	eligible, err := q.hasIndependentReviewer(r, p)
	if err != nil {
		return nil, err
	}
	if !eligible {
		return nil, reject(409, noIndependentReviewer)
	}
	r.SealedInput, err = q.api.Vault.SealBound(releaseRequestPrefix+r.ID, raw)
	if err != nil {
		return nil, err
	}
	if err = q.storeResourceRecord(key, r.ID); err != nil {
		return nil, err
	}
	return q.recordRelease(r, "release.request")
}

// The graph lock serializes policy edits, withdrawals, competing reviews and
// admissions. Checking a cached browser projection is never sufficient.
func (q *request) releaseForUpdate() (releaseRequest, releaseProtection, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return releaseRequest{}, releaseProtection{}, err
	}
	if err = q.graphLock(); err != nil {
		return releaseRequest{}, releaseProtection{}, err
	}
	r, err := q.releaseRequestByID(id)
	if err != nil {
		return r, releaseProtection{}, err
	}
	p, err := q.protectionFor(r.EnvironmentID)
	return r, p, err
}

func (q *request) checkReleaseApplicant(r releaseRequest) error {
	if err := r.Delivery.Check(q.Context(), q.db()); err != nil {
		return deploymentProblem(err)
	}
	if err := q.checkBaseline(r); err != nil {
		return deploymentProblem(err)
	}
	rev, err := q.releaseActorRevision(r.RequesterID, r, true, true)
	if err != nil {
		return err
	}
	if rev == "" || rev != r.RequesterRevision {
		return reject(409, "申请人资格已变化，请重新申请")
	}
	env, _, err := q.checkRunAccess(r.RequesterID, r.EnvironmentID, r.FlowID, r.ServerID)
	if err != nil || env.Revision != r.EnvironmentRevision || env.ProjectID != r.ProjectID {
		return reject(409, "发布范围已变化，请重新申请")
	}
	if r.Operation != nil {
		if !q.currentOperationRelease(r) {
			return reject(409, "项目操作、授权或父运行已变化")
		}
		return nil
	}
	_, err = q.currentRunPublication(graphStart{project: r.ProjectID, flowID: r.FlowID, version: r.Version, defaults: true}, false)
	if err != nil {
		return reject(409, "发布版本已变化，请重新申请")
	}
	return nil
}

func (q *request) decideRelease() (any, error) {
	b, err := q.body("decision", "comment")
	if err != nil {
		return nil, err
	}
	approve := b["decision"] == "APPROVE"
	if !approve && b["decision"] != "REJECT" {
		return nil, reject(400, "请选择通过或驳回")
	}
	comment, err := releaseNote(b, "comment", !approve)
	if err != nil {
		return nil, err
	}
	r, p, err := q.releaseForUpdate()
	if err != nil {
		return nil, err
	}
	if q.user.ID == r.RequesterID || !slices.Contains(p.ApproverIDs, q.user.ID) {
		return nil, reject(403, "需要指定的独立审批人")
	}
	rev, err := q.releaseActorRevision(q.user.ID, r, false, true)
	if err != nil {
		return nil, err
	}
	if rev == "" {
		return nil, reject(403, "审批目标不在授权范围内")
	}
	if r.state(p) != "PENDING" {
		return nil, reject(409, "申请已处理或失效")
	}
	if err = q.checkReleaseApplicant(r); err != nil {
		return nil, err
	}
	r.ReviewerID, r.ReviewerName, r.ReviewerRevision = q.user.ID, q.user.Username, rev
	r.ReviewedAt, r.Comment = now(), comment
	if approve {
		r.Status = "APPROVED"
		return q.recordRelease(r, "release.approve")
	}
	r.Status = "REJECTED"
	return q.recordRelease(r, "release.reject")
}

func (q *request) withdrawRelease() (any, error) {
	if _, err := q.body(); err != nil {
		return nil, err
	}
	r, p, err := q.releaseForUpdate()
	if err != nil {
		return nil, err
	}
	if r.RequesterID != q.user.ID {
		return nil, reject(403, "只有申请人可以撤回")
	}
	if s := r.state(p); s != "PENDING" && s != "APPROVED" {
		return nil, reject(409, "申请已处理或失效")
	}
	r.Status = "WITHDRAWN"
	return q.recordRelease(r, "release.withdraw")
}

func (q *request) replayReleaseInput(r releaseRequest) (*scopedRun, error) {
	raw, err := q.api.Vault.OpenBound(releaseRequestPrefix+r.ID, r.SealedInput, 100<<10)
	var b object
	if err != nil || json.Unmarshal([]byte(raw), &b) != nil {
		return nil, reject(409, "原始发布输入不可用，请重新申请")
	}
	in, err := parseScopedRun(b, true)
	if err != nil || in.environmentID != r.EnvironmentID || in.flowID != r.FlowID || in.version != r.Version || in.serverID != r.ServerID ||
		in.expected != r.ConfigurationHash || selectionHash([]string{in.hash, r.Reason}) != r.RequestHash {
		return nil, reject(409, "申请内容不匹配，请重新申请")
	}
	in.project = r.ProjectID
	if r.Operation != nil {
		var call operationInvocation
		if nodeDecode(b["operation"], &call) != nil || selectionHash(call.public()) != selectionHash(r.Operation) {
			return nil, reject(409, "原始项目操作不可用")
		}
		in.operation = &call
		if call.Source == "FLOW_CALL" {
			in.triggerType, in.triggerRule, in.ruleVersion = call.Source, call.ID, call.Revision
		}
	}
	in.key = "release-" + r.ID
	in.hash = selectionHash([]string{"release", r.ID, r.RequestHash})
	return in, nil
}

func (q *request) executeRelease() (any, error) {
	if q.api.SharedGraph != nil || q.api.Vault == nil {
		return nil, controlRunUnavailable()
	}
	if _, err := q.body(); err != nil {
		return nil, err
	}
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	var in scopedRun
	var runID string
	var created bool
	_, err = q.graphGitTransaction(&in.graphStart, true, func(q *request) (any, error) {
		// Obtain the project before locking. Reload the immutable request ID
		// after acquiring the same locks as other manual graph admissions.
		r, err := q.releaseRequestByID(id)
		if err != nil {
			return nil, err
		}
		if r.RequesterID != q.user.ID {
			return nil, reject(403, "只有申请人可以执行")
		}
		if err = q.lockRunProject(r.ProjectID); err != nil {
			return nil, err
		}
		r, err = q.releaseRequestByID(id)
		if err != nil {
			return nil, err
		}
		if r.Status == "EXECUTED" && r.RunID != "" {
			_, _, err = q.checkRunAccess(q.user.ID, r.EnvironmentID, r.FlowID, r.ServerID)
			runID = r.RunID
			return nil, err
		}
		p, err := q.protectionFor(r.EnvironmentID)
		if err != nil {
			return nil, err
		}
		if r.Status == "STALE" && r.StaleReason != "" {
			return nil, reject(409, r.StaleReason)
		}
		if r.state(p) != "APPROVED" || r.ReviewerID == r.RequesterID || !slices.Contains(p.ApproverIDs, r.ReviewerID) {
			return nil, reject(409, "申请未经独立审批或已失效")
		}
		if err = q.checkReleaseApplicant(r); err != nil {
			return nil, err
		}
		rev, err := q.releaseActorRevision(r.ReviewerID, r, false, true)
		if err != nil {
			return nil, err
		}
		if rev == "" || rev != r.ReviewerRevision {
			return nil, reject(409, "审批人资格已变化，请重新申请")
		}
		// Preserve server-side pins across the transaction's out-of-band
		// SSH checks. Each attempt repeats all authorization checks.
		if in.project == "" {
			body, err := q.replayReleaseInput(r)
			if err != nil {
				return nil, err
			}
			in = *body
		}
		plan, preview, err := q.scopedPlan(&in, true)
		if err != nil {
			return nil, err
		}
		if r.ExpiresAt <= now() {
			return nil, reject(409, "申请已过期")
		}
		runID = uuid.NewString()
		plan.approval = &r
		q.approvedEnvironment = r.EnvironmentID
		defer func() { q.approvedEnvironment = "" }()
		if err = q.insertScopedRun(&in, plan, preview, runID); err != nil {
			return nil, err
		}
		created = true
		r.Status, r.RunID = "EXECUTED", runID
		return q.recordRelease(r, "release.execute")
	})
	if err != nil {
		return nil, err
	}
	if created {
		if err = q.api.graphRunner().Advance(q.Context(), runID); err != nil {
			return nil, err
		}
	}
	var status string
	if err = q.row("select status from execution_flow_runs where id=? and created_by=?", runID, q.user.ID).Scan(&status); err != nil {
		return nil, err
	}
	return object{"runId": runID, "status": status}, nil
}
