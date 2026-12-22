package control

import (
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
)

func (q *request) checkUpstream(r *graphRule, def object) error {
	if r.kind != "UPSTREAM" {
		return nil
	}
	source := field(r.cfg, "upstreamFlowId")
	if _, err := triggerFlow(def, source); err != nil {
		return reject(400, "发布版本中缺少上游执行流")
	}
	rows, err := q.rows("select flow_id,config_json from execution_graph_triggers where project_id=? and kind='UPSTREAM' and enabled=1 and id<>?", r.project, r.id)
	if err != nil {
		return err
	}
	successors := map[string][]string{}
	for _, row := range rows {
		c, err := parseObject(row["config_json"])
		if err != nil {
			return err
		}
		key := field(c, "upstreamFlowId")
		successors[key] = append(successors[key], field(row, "flow_id"))
	}
	todo, seen := []string{r.flow}, map[string]bool{}
	for len(todo) > 0 {
		key := todo[0]
		todo = todo[1:]
		if key == source {
			return reject(409, "上游触发规则会形成循环，请选择其他入口")
		}
		if !seen[key] {
			seen[key] = true
			todo = append(todo, successors[key]...)
		}
	}
	return nil
}

// Build all target snapshots together. Changes to the server, credential revision,
// workspace, variables or selected flow invalidate the saved automatic approval.
func (q *request) triggerPlans(r *graphRule, def, meta object, commit bool) (graphStart, []*controlRunPlan, string, error) {
	in := graphStart{project: r.project, flowID: r.flow, version: r.version, triggerType: r.kind, triggerRule: r.id, ruleVersion: r.updated, inputs: object{}}
	if r.kind == flowEventKind && r.sceneID != "" {
		in.inputs["sceneId"] = r.sceneID
		in.sceneSource = true
	}
	if v := firstValue(meta["value"], r.cfg["inputValue"]); v != nil {
		in.inputs["value"] = v
	}
	flow, err := triggerFlow(def, r.flow)
	if err != nil {
		return in, nil, "", err
	}
	if e := entryPermitted(in, flow); e != nil {
		return in, nil, "", e
	}
	if issues := q.stepIssues(flow, true); len(issues) > 0 {
		return in, nil, "", graphCandidateRejected(issues[0])
	}
	if mappings := obj(r.cfg["parameterMappings"]); len(mappings) > 0 {
		parameters, err := triggerArtifactParameters(flow, mappings)
		if err != nil {
			return in, nil, "", err
		}
		in.inputs["parameters"] = parameters
	}
	if err := validateGraphInputs(in.inputs); err != nil {
		return in, nil, "", err
	}
	in.gitValidation = !commit
	if !commit {
		in.factRequests = needGraphFacts{}
	}
	var readers map[string]string
	if r.kind == "UPSTREAM" {
		in.upstreamFlow = field(r.cfg, "upstreamFlowId")
		if commit {
			in.upstreamRun = field(meta, "upstreamRunId")
		}
		start := findObject(items(flow["nodes"]), "type", "START")
		upstream, err := triggerFlow(def, in.upstreamFlow)
		if err != nil {
			return in, nil, "", err
		}
		end := findObject(items(upstream["nodes"]), "type", "END")
		for _, input := range items(at(start, "start", "artifacts")) {
			if at(input, "source") != "UPSTREAM" {
				continue
			}
			if readers == nil {
				// Approve producer identities before the upstream version is
				// known. Each event must select one of those same readers.
				ids, err := batchServerIDs(graphStart{}, upstream)
				if err != nil {
					return in, nil, "", reject(400, "关联产物的上游入口需要固定执行服务器")
				}
				readers = map[string]string{}
				for _, id := range ids {
					_, pin, err := taskworker.GraphRelayPin(q.Context(), q.tx, id, true)
					if err != nil {
						return in, nil, "", reject(409, "请先核对上游服务器的 SSH 身份并授权自动执行")
					}
					readers[id] = pin
				}
			}
			id := field(obj(input), "artifactDefinitionId")
			output := findObject(items(at(end, "finish", "artifacts")), "artifactDefinitionId", id)
			if r.cfg["upstreamStatus"] != "SUCCESS" || output == nil {
				return in, nil, "", reject(400, "关联产物要求上游成功，且上游结束节点必须登记同一产物定义")
			}
			if in.upstreamOutputs == nil {
				in.upstreamOutputs = make(map[string]object)
			}
			in.upstreamOutputs[id] = output
		}
	}
	if r.prepared != nil {
		in.gitPins = r.prepared.pins
		in.factPins = r.prepared.facts
	}
	var resolvedRef string
	if r.kind == "WEBHOOK" && at(findObject(items(flow["nodes"]), "type", "START"), "start", "scheduling", "pushes") == "EACH" && (r.cfg["webhookProtocol"] == "BEARER" || !sourceRule(r, flow) || r.cfg["tagPattern"] != nil) {
		return in, nil, "", reject(400, "逐次推送需要签名验证和明确的仓库分支，仅支持 Gitea 或签名 Webhook")
	}
	if sourceRule(r, flow) {
		if at(in.inputs, "parameters", "workspaceArtifactId") != nil {
			return in, nil, "", reject(400, "源码推送和轮询触发不能同时选择历史工作区")
		}
		scope, err := q.triggerCheckout(r, flow)
		if err != nil {
			return in, nil, "", err
		}
		resolvedRef = scope.ref
		if !commit {
			r.cfg["sourceId"] = scope.source
		} else {
			if !scope.bindRef(r.cfg, meta) || r.prepared == nil || r.prepared.scope != scope || r.prepared.head == "" || meta["commitSha"] != r.prepared.head {
				return in, nil, "", reject(409, "触发来源或 Git 引用已变化，请重新投递")
			}
			in.gitEvent = selectFields(meta, "sourceId", "repositoryId", "ref", "commitSha", "verifiedHead")
		}
	}
	if platformEntry(flow, in) {
		src, e := q.controlSource(in, &controlRunPlan{flow: flow, graphID: r.graph})
		if e != nil {
			return in, nil, "", e
		}
		plan, e := src.plan(in, nil, true)
		if e != nil {
			return in, nil, "", e
		}
		// Seal the publication and variable sources. Individual webhook payloads
		// may vary and are frozen separately with each accepted event.
		return in, []*controlRunPlan{plan}, selectionHash(resourceBindings([]any{r.project, r.version, r.flow, "PLATFORM", src.env, src.entries}, src.resources)), nil
	}
	ids, err := batchServerIDs(in, flow)
	if err != nil {
		return in, nil, "", err
	}
	batch, err := q.graphBatchInputs(in, &controlRunPlan{graphID: r.graph, flow: flow}, ids, commit)
	if err != nil {
		return in, nil, "", err
	}
	plans := make([]*controlRunPlan, len(ids))
	for i := range ids {
		if batch.issues[i] != nil {
			return in, nil, "", batch.issues[i]
		}
		plans[i], err = batch.source.plan(in, batch.targets[i], true)
		if err != nil {
			return in, nil, "", err
		}
	}
	if hasGraphFacts(flow) || slices.ContainsFunc(plans, func(p *controlRunPlan) bool { return at(p.snapshot, "simplified", "commandDigest") != nil }) {
		if !taskworker.AutomaticGraphEnabled(r.kind) {
			return in, nil, "", reject(403, "自动交付入口 "+r.kind+" 尚未放行")
		}
		var allowed int
		if err = q.row("select count(*) from servers s join credentials c on c.id=s.credential_id where s.id in ("+q.listParam()+") and s.is_active=1 and c.status='ACTIVE' and c.nonce=s.automatic_execution_credential_nonce", encode(ids)).Scan(&allowed); err != nil {
			return in, nil, "", err
		}
		if allowed != len(ids) {
			return in, nil, "", reject(403, "请先复核目标服务器的 SSH 身份并授权自动执行")
		}
	}
	bindings := resourceBindings([]any{r.project, r.version, r.flow, batch.targets, batch.source.env, batch.source.entries, batch.source.root}, batch.source.resources)
	access, err := q.buildAccess(r, flow, meta, ids, batch.targets, plans, commit)
	if err != nil {
		return in, nil, "", err
	}
	if access != nil {
		bindings = append(bindings, access.Digest())
		for _, plan := range plans {
			plan.snapshot["buildAccess"] = access
		}
	}
	if hasGraphFacts(flow) {
		bindings = append(bindings, graphFactFlowHash(flow))
	}
	if len(batch.source.git) > 0 {
		bindings = append(bindings, batch.source.git, resolvedRef)
		if filter := r.cfg["pushFilter"]; filter != nil {
			bindings = append(bindings, filter)
		}
		if !commit {
			r.probeBindings = make(map[string]string, len(ids))
			for i, id := range ids {
				r.probeBindings[id] = graphGitBinding(in, batch.targets[i], batch.source.git)
			}
		}
	}
	assets, err := triggerTargetBindings(plans, readers, commit)
	if err != nil {
		return in, nil, "", err
	}
	bindings = append(bindings, assets...)
	pin := selectionHash(bindings)
	return in, plans, pin, nil
}

func (q *request) validateTriggerPlan(r *graphRule, def object) error {
	if err := q.checkUpstream(r, def); err != nil {
		return err
	}
	_, _, pin, err := q.triggerPlans(r, def, nil, false)
	if err == nil {
		r.cfg["planPin"] = pin
	}
	return err
}

func (q *request) triggerOwner(r *graphRule) (User, error) {
	var user User
	err := q.row("select id,username,role from users where id=? and role='ADMIN' and status='ACTIVE' and must_change_password=0", r.actor).Scan(&user.ID, &user.Username, &user.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, reject(409, "规则管理员的授权已失效，请重新确认规则")
	}
	return user, err
}

func (q *request) validateTriggerFollow(r *graphRule, def object, version int64, lock bool) error {
	if !approvedTrigger(r.cfg) {
		return reject(409, triggerApprovalRequired)
	}
	if _, err := q.triggerOwner(r); err != nil {
		return err
	}
	if r.kind == "WEBHOOK" {
		if _, _, err := q.webhookKey(r.cfg, lock, false); err != nil {
			return err
		}
	}
	r.version = version
	return q.validateTriggerPlan(r, def)
}

func (q *request) checkFollowingRules(graph string, def object, version, stamp int64) ([]object, error) {
	rows, err := q.rows("select id from execution_graph_triggers where project_id=? and enabled=1 order by id", q.graphProject())
	if err != nil {
		return nil, err
	}
	var issues []object
	for _, row := range rows {
		r, err := q.loadRule(field(row, "id"))
		if err != nil {
			return nil, err
		}
		if r.cfg["followLatest"] == false {
			continue
		}
		if r.graph != graph {
			return nil, reject(409, "项目执行图归属已变化")
		}
		if err = q.validateTriggerFollow(r, def, version, stamp != 0); err != nil {
			var p *problem
			if !errors.As(err, &p) {
				return nil, err
			}
			msg := "触发器「" + r.name + "」无法跟随新版本，请修改或暂停该规则。" + p.message
			if stamp != 0 {
				return nil, reject(409, msg)
			}
			issues = append(issues, object{"flowId": r.flow, "nodeId": r.flow, "message": msg, "severity": "ERROR"})
			continue
		}
		if stamp == 0 {
			continue
		}
		r.cfg["revision"] = uuid.NewString()
		r.cfg["unpublished"] = false
		if _, err = q.exec("update execution_graph_triggers set version=?,config_json=?,updated_at=? where id=?", version, encode(r.cfg), stamp, r.id); err != nil {
			return nil, err
		}
	}
	return issues, nil
}

func triggerMatches(cfg, meta object) bool {
	return (cfg["repositoryId"] == nil || cfg["repositoryId"] == meta["repositoryId"]) &&
		(cfg["ref"] == nil || cfg["ref"] == meta["ref"]) && strings.HasPrefix(field(meta, "ref"), field(cfg, "refPrefix"))
}

// Only explicitly configured constants may supplement the published defaults.
func triggerArtifactParameters(flow, mappings object) (object, error) {
	allowed := map[string]bool{}
	if rt := catalogRuntime(flow); rt["supportsWorkspaceInput"] == true && rt["needsWorkspaceInput"] == false {
		allowed["workspaceArtifactId"] = true
	}
	start := findObject(items(flow["nodes"]), "type", "START")
	for _, raw := range items(at(start, "start", "artifacts")) {
		input := obj(raw)
		if input["source"] == "RUN_PARAMETER" {
			key := field(input, "key")
			if key == "" {
				key = field(input, "artifactDefinitionId")
			}
			allowed["artifact:"+key] = true
		}
	}
	defs, err := graphdraft.ReadRunParameters(obj(start["start"]))
	if err != nil {
		return nil, reject(400, err.Error())
	}
	declared := map[string]graphdraft.RunParameter{}
	for _, p := range defs {
		declared["input:"+p.Key] = p
	}
	params := object{}
	for key, raw := range mappings {
		m := obj(raw)
		if p, ok := declared[key]; ok {
			if !known(m, "source", "value") || m["source"] != "VALUE" || !p.Valid(m["value"]) {
				return nil, reject(400, "请为运行参数提供符合声明的固定值")
			}
			params[key] = m["value"]
			continue
		}
		if !allowed[key] || !known(m, "source", "value") || m["source"] != "VALUE" || !catalogRunID.MatchString(field(m, "value")) {
			return nil, reject(400, "触发参数只能为开始节点的手动产物输入指定固定版本")
		}
		params[key] = m["value"]
	}
	return params, nil
}

// Every destination must independently prove the producer grant. The
// ordered target list is already pinned in triggerPlans. Keep the original
// digest when all targets share the same artifact selection, and bind any
// per-target differences explicitly to their destination.
func triggerTargetBindings(plans []*controlRunPlan, readers map[string]string, commit bool) ([]any, error) {
	var result []any
	if len(readers) > 0 {
		result = append(result, readers)
	}
	var common string
	for index, plan := range plans {
		snapshot := obj(plan.snapshot["simplified"])
		if commit {
			for _, raw := range items(snapshot["artifactInputs"]) {
				entry := obj(raw)
				if entry["source"] == "UPSTREAM" && (field(entry, "sourcePin") == "" || readers[field(entry, "sourceServerId")] != entry["sourcePin"]) {
					return nil, reject(409, "产物来源不在已确认的上游服务器内")
				}
			}
		}
		var target []any
		if images := items(at(snapshot, "finish", "images")); len(images) > 0 {
			target = append(target, images)
		}
		if snapshot["workspaceSource"] != nil {
			target = append(target, snapshot["workspaceSource"])
		}
		if len(items(snapshot["artifactInputs"])) > 0 || len(items(snapshot["pathArtifacts"])) > 0 {
			target = append(target, graphTriggerInputBindings(snapshot["artifactInputs"]), snapshot["pathArtifacts"])
		}
		hash := selectionHash(target)
		if index == 0 {
			common = hash
			result = append(result, target...)
		} else if hash != common {
			result = append(result, object{"serverId": plan.server, "artifacts": target})
		}
	}
	return result, nil
}
