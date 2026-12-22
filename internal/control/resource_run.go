package control

import (
	"database/sql"
	"errors"
	"maps"
	"slices"

	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// Only the server may translate a named environment to a project. A member
// never gets the whole editor graph or the ordinary run's verbose response.
type scopedRun struct {
	graphStart
	environmentID, serverID string
}

func (a *API) resourceRunRoutes(r chi.Router) {
	a.artifactSourceRoutes(r)
	register := func(path string, status int, submit bool) {
		a.direct(r, "POST", path, status, operator, func(q *request) (any, error) {
			if a.SharedGraph != nil {
				return nil, controlRunUnavailable()
			}
			keys := []string{"environmentId", "flowId", "serverId", "version", "inputs"}
			if submit {
				keys = append(keys, "idempotencyKey", "expectedConfigurationHash")
			}
			b, err := q.body(keys...)
			if err != nil {
				return nil, err
			}
			in, err := parseScopedRun(b, submit)
			if err != nil {
				return nil, err
			}
			if submit {
				return q.runScoped(in)
			}
			return q.graphGitTransaction(&in.graphStart, false, func(q *request) (any, error) {
				_, preview, err := q.scopedPlan(in, false)
				return preview, err
			})
		})
	}
	register("access/preview", 200, false)
	register("access/run", 201, true)
}

func parseScopedRun(b object, submit bool) (*scopedRun, error) {
	in := &scopedRun{environmentID: field(b, "environmentId"), serverID: field(b, "serverId")}
	in.flowID = field(b, "flowId")
	if !buildFilterID(in.environmentID) || !buildFilterID(in.serverID) ||
		!flowPath.MatchString(in.flowID) || !inRange(b["version"], 1, 2147483647, true) {
		return nil, reject(400, "请选择发布环境、执行入口、版本和一台服务器")
	}
	in.version = int64(b["version"].(float64))
	in.inputs = object{}
	if b["inputs"] != nil {
		inputs := obj(b["inputs"])
		if !known(inputs, "sceneId", "value", "parameters") {
			return nil, reject(400, "请通过环境选择执行服务器，输入仅允许已声明的参数和条件值")
		}
		in.inputs = maps.Clone(inputs)
	}
	in.inputs["serverIds"] = []any{in.serverID}
	if err := validateGraphInputs(in.inputs); err != nil {
		return nil, err
	}
	if submit {
		in.key, in.expected = field(b, "idempotencyKey"), field(b, "expectedConfigurationHash")
		if !graphRunKey.MatchString(in.key) || !planHash.MatchString(in.expected) {
			return nil, reject(400, "请先预览本次运行并提供有效的提交标识")
		}
		in.hash = selectionHash([]any{"access/run", in.environmentID, in.flowID, in.version, in.inputs, in.expected})
	}
	return in, nil
}

func (q *request) checkRunAccess(userID, environmentID, flowID, serverID string) (releaseEnvironment, resourceScope, error) {
	scope, err := q.resourceScopeFor(userID)
	if err != nil {
		return releaseEnvironment{}, scope, err
	}
	envs, err := q.releaseEnvironments()
	if err != nil {
		return releaseEnvironment{}, scope, err
	}
	for _, env := range envs {
		if env.ID != environmentID || !slices.Contains(env.FlowIDs, flowID) || !slices.Contains(env.ServerIDs, serverID) {
			continue
		}
		if !scope.Restricted || slices.Contains(scope.ProjectIDs, env.ProjectID) &&
			slices.Contains(scope.EnvironmentIDs, env.ID) && slices.Contains(scope.RunEnvironmentIDs, env.ID) &&
			slices.Contains(scope.ServerIDs, serverID) {
			return env, scope, nil
		}
	}
	return releaseEnvironment{}, scope, reject(403, "项目、发布环境、入口或执行服务器不在授权范围内")
}

// Manual runtime parameters and fixed artifact references can both resolve
// to a different host. Check the physical instance, not its logical ID,
// before graphGitTransaction initiates any out-of-transaction probe.
func scopedArtifactAccess(pins *needGraphArtifacts, env releaseEnvironment, scope resourceScope) error {
	if pins == nil || !scope.Restricted {
		return nil
	}
	for _, ev := range pins.selection.Checks {
		for _, id := range []string{field(ev.Row, "server_id"), field(ev.Physical, "serverId"), ev.Host.ID} {
			if id != "" && (!slices.Contains(env.ServerIDs, id) || !slices.Contains(scope.ServerIDs, id)) {
				return reject(403, "产物来源服务器不在当前环境授权范围内")
			}
		}
	}
	return nil
}

func (q *request) scopedPlan(in *scopedRun, commit bool) (*controlRunPlan, object, error) {
	env, scope, err := q.checkRunAccess(q.user.ID, in.environmentID, in.flowID, in.serverID)
	if err != nil {
		return nil, nil, err
	}
	if in.project != "" && in.project != env.ProjectID {
		return nil, nil, reject(409, "发布环境已变化，请重新预览")
	}
	in.project = env.ProjectID
	current := in.graphStart
	current.defaults = in.operation == nil // Only a server-resolved operation pins a published revision.
	pub, err := q.currentRunPublication(current, false)
	if err != nil {
		return nil, nil, err
	}
	if fixed := frozenServerIDs(pub.flow, nil); len(fixed) > 0 && (len(fixed) != 1 || fixed[0] != in.serverID) {
		return nil, nil, reject(403, "已发布入口的执行目标与选择的服务器不匹配")
	}

	sources, err := q.deliveryPolicy(env.ID)
	if err != nil {
		return nil, nil, err
	}
	var delivery *runledger.Delivery
	if scope.Restricted {
		delivery = &runledger.Delivery{Actor: q.user.ID, Environment: env.ID, EnvironmentRevision: env.Revision, ScopeRevision: scope.Revision, Sources: sources.Revision}
	}
	// These callbacks run outside the planning transaction, including after
	// a potentially long SSH handshake. They may not reuse a previous grant.
	actor, flowHash := q.user.ID, graphFactFlowHash(pub.flow)
	in.resourceGuard = func(r *request) error {
		_, err := readSnapshot(operator, func(live *request) (any, error) {
			if delivery.Check(live.Context(), live.db()) != nil {
				return nil, reject(409, "交付授权已变化，请重新预览")
			}
			actual, grant, err := live.checkRunAccess(live.user.ID, env.ID, current.flowID, in.serverID)
			if err != nil {
				return nil, err
			}
			v, err := live.currentRunPublication(current, false)
			if err != nil {
				return nil, err
			}
			if live.user.ID != actor || env.Revision != actual.Revision || scope.Revision != grant.Revision ||
				actual.ProjectID != current.project || graphFactFlowHash(v.flow) != flowHash {
				return nil, reject(409, "授权或发布内容已变化，请重新预览")
			}
			return nil, nil
		})(r)
		return err
	}
	in.probeGuard = func(r *request, _ string) error { return in.resourceGuard(r) }
	if err = q.checkDelivery(in.artifactPins, env, scope, in.flowID, sources); err != nil {
		return nil, nil, err
	}
	plan, err := q.prepareControlRun(in.graphStart, commit)
	if err != nil {
		var need *needGraphArtifacts
		if errors.As(err, &need) {
			if denied := q.checkDelivery(need, env, scope, in.flowID, sources); denied != nil {
				return nil, nil, denied
			}
		}
		return nil, nil, err
	}
	if selected := at(plan.snapshot, "simplified", "scene", "environmentId"); selected != nil && selected != in.environmentID {
		return nil, nil, reject(403, "实例与获准的发布环境不一致")
	}
	if plan.server != in.serverID || graphFactFlowHash(plan.flow) != flowHash {
		return nil, nil, reject(409, "执行目标或发布版本已变化，请重新预览")
	}
	policy, err := q.matchProductionBoundary(in.project, in.flowID, plan.server)
	if err != nil {
		return nil, nil, err
	}
	if policy.EnvironmentID != "" && policy.EnvironmentID != env.ID {
		return nil, nil, reject(403, "请使用受保护的发布环境发起申请")
	}
	steps := make([]string, 0, len(plan.selection.Selected))
	for _, id := range plan.selection.Selected {
		node := findObject(items(plan.flow["nodes"]), "id", id)
		steps = append(steps, field(node, "name"))
	}
	// Preserve the native digest in the execution record. The web receipt
	// additionally binds the actor, authorization revisions and input values.
	var review releaseRequest
	var blockedReason string
	review.captureSources(plan.snapshot)
	if policy.EnvironmentID != "" {
		baseline, err := q.previewDeployment(in.project, plan)
		if err != nil {
			return nil, nil, err
		}
		review.Baseline = baseline
		if !commit {
			review.RequesterID, review.EnvironmentID, review.ProjectID, review.ServerID = actor, env.ID, env.ProjectID, plan.server
			eligible, err := q.hasIndependentReviewer(review, policy)
			if err != nil {
				return nil, nil, err
			}
			if !eligible {
				blockedReason = noIndependentReviewer
			}
		}
	}
	receipt := []any{actor, scope.Revision, env.ID, env.Revision, in.project, in.flowID, in.version, in.inputs, flowHash, plan.digest, policy.Revision, review.Baseline}
	if delivery != nil && len(review.ArtifactIDs) > 0 {
		delivery.ArtifactIDs = review.ArtifactIDs
		plan.snapshot["delivery"] = delivery
		receipt = append(receipt, delivery)
	}
	if in.operation != nil {
		receipt = append(receipt, in.operation)
	}
	digest := selectionHash(receipt)
	return plan, object{"environmentId": env.ID, "projectId": in.project, "flowId": in.flowID, "serverId": plan.server,
		"version": in.version, "configurationHash": digest, "scene": at(plan.snapshot, "simplified", "scene"), "baseline": review.Baseline, "artifactIds": review.ArtifactIDs, "artifactFingerprints": review.ArtifactFingerprints, "runtimeInputs": review.RuntimeInputs, "commitShas": review.CommitSHAs, "steps": steps, "protected": policy.EnvironmentID != "", "approvalBlockedReason": optionalString(blockedReason)}, nil
}

func (q *request) insertScopedRun(in *scopedRun, plan *controlRunPlan, preview object, id string) error {
	if in.expected == "" || in.expected != preview["configurationHash"] {
		return reject(409, "授权、输入或执行计划已变化，请重新预览")
	}
	plan.snapshot["resourceEnvironmentId"] = in.environmentID
	if err := q.insertControlRun(in.graphStart, plan, id); err != nil {
		return err
	}
	if plan.snapshot["delivery"] != nil {
		sources := []object{}
		for _, v := range items(at(plan.snapshot, "simplified", "artifactInputs")) {
			if at(v, "artifactId") != nil {
				sources = append(sources, selectFields(obj(v), "artifactId", "artifactDefinitionId", "sourceServerId", "fingerprint"))
			}
		}
		detail := object{"projectId": in.project, "environmentId": in.environmentID, "flowId": in.flowID, "targetServerId": in.serverID, "sources": sources}
		if plan.approval != nil {
			detail["requestId"] = plan.approval.ID
		}
		return q.audit("artifact.deliver", "flow-run", id, detail)
	}
	return nil
}

func (q *request) runScoped(in *scopedRun) (any, error) {
	var id string
	_, err := q.graphGitTransaction(&in.graphStart, true, func(q *request) (any, error) {
		env, _, err := q.checkRunAccess(q.user.ID, in.environmentID, in.flowID, in.serverID)
		if err != nil {
			return nil, err
		}
		in.project = env.ProjectID
		if err := q.lockRunProject(in.project); err != nil {
			return nil, err
		}
		// Never repeat a remote probe on a retry of a committed submission.
		var hash string
		var live bool
		err = q.row("select id,request_hash,deleted_at is null from execution_flow_runs where project_id=? and created_by=? and idempotency_key=?", in.project, q.user.ID, in.key).Scan(&id, &hash, &live)
		if err == nil {
			if !live || hash != in.hash {
				return nil, reject(409, "此提交标识已用于另一组运行参数")
			}
			// The environment may have changed while waiting on the graph lock.
			_, _, err = q.checkRunAccess(q.user.ID, in.environmentID, in.flowID, in.serverID)
			return nil, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		plan, preview, err := q.scopedPlan(in, true)
		if err != nil {
			return nil, err
		}
		id = uuid.NewString()
		return nil, q.insertScopedRun(in, plan, preview, id)
	})
	if err != nil {
		return nil, err
	}
	if err := q.api.graphRunner().Advance(q.Context(), id); err != nil {
		return nil, err
	}
	var status string
	if err := q.row("select status from execution_flow_runs where id=? and created_by=?", id, q.user.ID).Scan(&status); err != nil {
		return nil, err
	}
	return object{"runId": id, "status": status}, nil
}
