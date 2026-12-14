package control

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const agentFlowTool = "run_execution_flow"

func agentFlowSchema() object {
	return object{"type": "function", "function": object{
		"name": agentFlowTool, "description": "为当前已发布、配置单台固定目标的执行流创建人工审批提案。仅允许入口声明的产物 ID，不会直接运行。",
		"parameters": object{"type": "object", "additionalProperties": false, "required": []string{"projectId", "flowId", "version"},
			"properties": object{"projectId": object{"type": "string"}, "flowId": object{"type": "string"}, "version": object{"type": "integer", "minimum": 1},
				"parameters": object{"type": "object", "additionalProperties": object{"type": "string"}}}},
	}}
}

// The same outer operator transaction protects every kind of approval. A Git
// probe rolls it back before any SSH I/O, then starts over from the owned row.
func (q *request) confirmAgentProposal() (any, error) {
	var in graphStart
	return q.graphGitTransaction(&in, true, func(q *request) (any, error) { return q.confirmAgentProposalTx(&in) })
}

// Read-only turns remain available while a prior flow is running. Serialize
// subsequent writes against the same conversation and durable run receipt.
func (q *request) noPendingProposal(conversation string) error {
	if err := q.noPendingReview(conversation); err != nil {
		return err
	}
	var live bool
	if err := q.row(`select exists(select 1 from ai_action_proposals p join execution_flow_runs r on r.created_by=p.created_by and r.idempotency_key=('ai-' || p.id)
		where p.created_by=? and p.conversation_id=? and p.action_type=? and p.status='APPROVED' and r.finished_at is null)`, q.user.ID, conversation, agentFlowTool).Scan(&live); err != nil {
		return err
	}
	if live {
		return reject(409, "请先等待本对话的执行流结束，再提交下一步")
	}
	return nil
}

type agentFlowReview struct {
	id, conversation, access, resources string
	c                                   ownedConversation
	scopes                              map[string]proposalScope
	turn                                *chatTurn
	snapshot                            string
}

func (r agentFlowReview) grant(prepared, preview object) string {
	return encode(object{"kind": "go-flow-v1", "digest": selectionHash([]any{r.id, r.conversation, r.c.project, r.c.page, r.c.mode, r.access, r.resources, prepared, preview})})
}

func agentFlowDrift() error {
	return reject(409, "执行流版本、运行配置或会话权限已变化，请重新生成提案")
}

func (r agentFlowReview) parse(in *graphStart, args object) error {
	project, flow := strings.ToLower(field(args, "projectId")), field(args, "flowId")
	params := object{}
	if v, ok := args["parameters"]; ok {
		params = obj(v)
	}
	if !known(args, "projectId", "flowId", "version", "parameters") || !agentPolicyID(project) || !flowPath.MatchString(flow) || !inRange(args["version"], 1, 2147483647, true) || params == nil {
		return reject(400, "请选择已发布的项目、执行流和版本")
	}
	if project == systemProject || r.c.project != "" && project != r.c.project || !slices.Contains([]string{"CONFIRM", "FULL_CONTROL"}, r.c.mode) || r.c.page != nil && r.c.page["kind"] != "SERVICE" {
		return reject(403, "执行流超出会话授权范围")
	}
	*in = graphStart{project: project, flowID: flow, version: int64(args["version"].(float64)), key: "ai-" + r.id, inputs: object{"parameters": params}, gitPins: in.gitPins, factPins: in.factPins, artifactPins: in.artifactPins}
	return validateGraphInputs(in.inputs)
}

// Recheck a pending proposal (or the active chat lease) after a blocked SSH
// handshake. An actor with ordinary operator access may have lost AI access.
func (r agentFlowReview) probeGuard(binding string, publication graphStart, hash string) func(*request, string) error {
	return func(q *request, actual string) error {
		if actual != binding {
			return agentFlowDrift()
		}
		_, err := readSnapshot(operator, func(q *request) (any, error) {
			livePlan, err := q.currentRunPublication(publication, false)
			if err != nil {
				return nil, err
			}
			if selectionHash(livePlan.flow) != hash {
				return nil, agentFlowDrift()
			}
			if r.turn != nil {
				return nil, r.turn.check(q)
			}
			var live bool
			if err := q.row(`select exists(select 1 from ai_action_proposals p join ai_conversations c on c.id=p.conversation_id and c.user_id=p.created_by
				where p.id=? and p.created_by=? and c.id=? and p.action_type=? and p.status='PENDING' and p.expires_at>? and p.policy_snapshot_json=? and c.resources_json=? and c.permission_mode=?)`,
				r.id, q.user.ID, r.conversation, agentFlowTool, now(), r.snapshot, r.resources, r.c.mode).Scan(&live); err != nil {
				return nil, err
			}
			if !live {
				return nil, agentFlowDrift()
			}
			c, err := q.ownedConversation(r.conversation)
			if err != nil {
				return nil, err
			}
			a, err := q.historyGrants(c.page, c.project)
			if err != nil {
				return nil, err
			}
			if a.key != r.access || c.project != r.c.project || encode(c.page) != encode(r.c.page) {
				return nil, agentFlowDrift()
			}
			return nil, nil
		})(q)
		return err
	}
}

func (r agentFlowReview) allow(q *request, project string, hosts, repos []string) error {
	if err := checkToolScope(r.scopes, "list_execution_flows", project, hosts, repos); err != nil {
		return err
	}
	ok, err := proposalVisible(preparedProposal{Action: agentFlowTool, ProjectID: project, ServerIDs: hosts, SourceRepositoryIDs: repos}, r.scopes, q.user.Role, r.c.mode, true)
	if err != nil {
		return err
	}
	if !ok {
		return reject(403, "当前策略不允许该执行流或关联资源")
	}
	return nil
}

// Authorize the published graph and all resolved relay servers and source
// repositories before asking the graph runtime to resolve any remote refs.
func (r agentFlowReview) prepare(q *request, in *graphStart, stored object) (*controlRunPlan, object, object, error) {
	if q.api.GraphRunner == nil || q.api.SharedGraph != nil {
		return nil, nil, nil, controlRunUnavailable()
	}
	if err := r.allow(q, in.project, nil, nil); err != nil {
		return nil, nil, nil, err
	}
	if err := q.lockRunProject(in.project); err != nil {
		return nil, nil, nil, err
	}
	current := *in
	current.defaults = true // Require the current publication, including on approval.
	pub, err := q.currentRunPublication(current, false)
	if err != nil {
		return nil, nil, nil, err
	}
	start := findObject(items(pub.flow["nodes"]), "type", "START")
	service := field(obj(at(start, "start", "release")), "serviceId")
	services := []string{}
	if service != "" {
		services = append(services, service)
	}
	if r.c.page != nil && (service == "" || r.c.page["serviceId"] != service) || pub.flow["serviceId"] != nil && pub.flow["serviceId"] != service {
		return nil, nil, nil, reject(403, "执行流与当前服务不匹配")
	}
	fixed := frozenServerIDs(pub.flow, nil)
	if len(fixed) != 1 || !agentPolicyID(fixed[0]) {
		return nil, nil, nil, reject(400, "执行流必须绑定一台固定的执行服务器")
	}
	repos := []string{}
	for _, v := range items(at(start, "start", "sources")) {
		repos = append(repos, field(obj(v), "repositoryId"))
	}
	if err := r.allow(q, in.project, fixed, repos); err != nil {
		return nil, nil, nil, err
	}
	src, err := q.controlSource(*in, pub)
	if err != nil {
		return nil, nil, nil, err
	}
	hosts := slices.Clone(fixed)
	if id := field(src.history, "serverId"); id != "" {
		hosts = append(hosts, id)
	}
	for _, v := range items(src.history["sources"]) {
		repos = append(repos, field(obj(v), "repositoryId"))
	}
	for _, v := range src.git {
		repos = append(repos, field(obj(v["source"]), "repositoryId"))
	}
	var artifacts []string
	if src.artifacts != nil {
		for _, v := range src.artifacts.Inputs {
			if v.ArtifactID != "" {
				hosts = append(hosts, v.ServerID)
				artifacts = append(artifacts, v.ArtifactID)
			}
		}
	}
	if len(artifacts) > 0 {
		rows, err := q.rows("select distinct repository_id from artifact_sources where artifact_id in ("+q.listParam()+") limit 201", encode(artifacts))
		if err != nil {
			return nil, nil, nil, err
		}
		if len(rows) > 200 {
			return nil, nil, nil, reject(400, "产物来源范围过大")
		}
		for _, row := range rows {
			if id := field(row, "repository_id"); id != "" && id != "00000000-0000-4000-8000-000000000000" {
				repos = append(repos, id)
			}
		}
	}
	slices.Sort(hosts)
	slices.Sort(repos)
	hosts, repos = slices.Compact(hosts), slices.Compact(repos)
	if err := r.allow(q, in.project, hosts, repos); err != nil {
		return nil, nil, nil, err
	}
	target, err := q.controlRunTarget(*in, start, fixed, true)
	if err != nil {
		return nil, nil, nil, err
	}
	identity := selectionHash([]any{pub.graphID, pub.flow, target, src.git, src.history, src.artifacts, src.env, src.entries, src.root, hosts, repos})
	if stored != nil && stored["publicationHash"] != identity {
		return nil, nil, nil, agentFlowDrift()
	}
	binding := graphGitBinding(*in, target, src.git)
	guard := r.probeGuard(binding, current, selectionHash(pub.flow))
	in.probeGuard = guard
	// Recheck the conversation or proposal before probing artifacts or
	// server facts, even when there are no Git sources.
	in.resourceGuard = func(q *request) error { return guard(q, binding) }
	if err = q.graphArtifactInputs(*in, src, fixed); err != nil {
		return nil, nil, nil, err
	}
	plan, err := src.plan(*in, target, true)
	if err != nil {
		return nil, nil, nil, err
	}

	// Deliberately project identities only. The frozen execution snapshot
	// contains scripts, variables, SSH details and repository credentials.
	nodes, deliveries := []object{}, []object{}
	for _, id := range plan.selection.Selected {
		n := findObject(items(pub.flow["nodes"]), "id", id)
		nodes = append(nodes, object{"nodeId": id, "name": redactModelText(field(n, "name"), ""), "type": n["type"]})
		if n["type"] == "SOURCE_REVIEW" {
			deliveries = append(deliveries, object{"nodeId": id, "requireCodeReview": true})
		}
	}
	payload := object{"projectId": in.project, "flowId": in.flowID, "version": in.version, "parameters": in.inputs["parameters"]}
	prepared := object{"action": agentFlowTool, "conversationId": r.conversation, "projectId": in.project, "serverIds": hosts, "sourceRepositoryIds": repos, "publicationHash": identity, "bindingsHash": plan.digest, "payload": payload}
	preview := object{"projectId": in.project, "flowId": in.flowID, "flowName": redactModelText(field(pub.flow, "name"), ""), "version": in.version, "serviceIds": services, "serverIds": hosts, "repositoryIds": repos, "nodes": nodes, "deliveries": deliveries}
	return plan, prepared, preview, nil
}

func (turn *chatTurn) proposeAgentFlow(q *request, id string, args object) (any, error) {
	var in graphStart
	return q.graphGitTransaction(&in, true, func(q *request) (any, error) {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		if err := turn.check(q); err != nil {
			return nil, err
		}
		if err := q.noPendingProposal(turn.scope.Conversation); err != nil {
			return nil, err
		}
		scopes, err := q.proposalScopes()
		if err != nil {
			return nil, err
		}
		r := agentFlowReview{id: id, conversation: turn.scope.Conversation, access: turn.scope.Access, resources: turn.scope.Resources,
			c: ownedConversation{project: turn.project, page: turn.page, mode: turn.scope.Mode}, turn: turn, scopes: scopes}
		if err = r.parse(&in, args); err != nil {
			return nil, err
		}
		_, prepared, preview, err := r.prepare(q, &in, nil)
		if err != nil {
			return nil, err
		}
		at := now()
		until := at + (15 * time.Minute).Milliseconds()
		if _, err = q.exec(`insert into ai_action_proposals(id,created_by,conversation_id,action_type,payload_json,preview_json,risk_level,policy_snapshot_json,status,expires_at,created_at)
			values(?,?,?,?,?,?,'HIGH',?,'PENDING',?,?)`, id, q.user.ID, r.conversation, agentFlowTool, encode(prepared), encode(preview), r.grant(prepared, preview), until, at); err != nil {
			return nil, err
		}
		if err = q.audit("ai.proposal.create", "ai_proposal", id, object{"action": agentFlowTool, "projectId": in.project, "flowId": in.flowID, "version": in.version}); err != nil {
			return nil, err
		}
		turn.proposal = object{"id": id, "actionType": agentFlowTool, "payload": prepared["payload"], "preview": preview, "riskLevel": "HIGH", "status": "PENDING", "expiresAt": until, "createdAt": at, "conversationId": r.conversation}
		return object{"status": "PENDING_CONFIRMATION", "proposalId": id, "expiresAt": until}, nil
	})
}

func (q *request) confirmAgentFlow(row object, in *graphStart) (any, error) {
	r := agentFlowReview{id: field(row, "id"), conversation: field(row, "conversationId")}
	var err error
	r.c, err = q.ownedConversation(r.conversation)
	if err != nil {
		return nil, err
	}
	r.scopes, err = q.proposalScopes()
	if err != nil {
		return nil, err
	}
	stored, err := parseObject(row["payload_json"])
	if err != nil {
		return nil, err
	}
	preview, err := parseObject(row["preview_json"])
	if err != nil {
		return nil, err
	}
	if err = presentAgentProposal(row, r.scopes, q.user.Role, true); err != nil {
		return nil, err
	}
	if row["scopeRevoked"] == true {
		return nil, reject(403, "提案授权已失效")
	}
	if err = q.row(`select coalesce(p.policy_snapshot_json,''),c.resources_json from ai_action_proposals p join ai_conversations c on c.id=p.conversation_id and c.user_id=p.created_by where p.id=? and p.created_by=?`, r.id, q.user.ID).Scan(&r.snapshot, &r.resources); err != nil {
		return nil, err
	}
	access, err := q.historyGrants(r.c.page, r.c.project)
	if err != nil {
		return nil, err
	}
	r.access = access.key
	var refs []object
	if err = json.Unmarshal([]byte(r.resources), &refs); err != nil {
		return nil, err
	}
	for _, ref := range refs {
		if err = q.checkChatResource(r.c, ref); err != nil {
			return nil, err
		}
	}
	receipt := obj(preview["graphRun"])
	if row["status"] == "APPROVED" {
		delete(preview, "graphRun")
	}
	if stored["conversationId"] != r.conversation || r.grant(stored, preview) != r.snapshot {
		return nil, agentFlowDrift()
	}
	if err = r.parse(in, obj(stored["payload"])); err != nil {
		return nil, err
	}
	in.hash = graphRunDigest([]any{in.flowID, in.version, in.inputs, stored["bindingsHash"]})
	switch row["status"] {
	case "APPROVED":
		// No new Git probe on retries. Look up the actual committed run,
		// including its current status, instead of trusting a client receipt.
		runs, err := q.rows(`select id, project_id as "projectId",flow_id as "flowId",version,status from execution_flow_runs where id=? and project_id=? and flow_id=? and version=? and created_by=? and idempotency_key=? and request_hash=? and configuration_hash=? and deleted_at is null`, receipt["id"], in.project, in.flowID, in.version, q.user.ID, in.key, in.hash, stored["bindingsHash"])
		if err != nil {
			return nil, err
		}
		if len(runs) != 1 {
			return nil, agentFlowDrift()
		}
		runs[0]["flowName"] = preview["flowName"]
		return object{"proposal": row, "graphRun": runs[0]}, nil
	case "PENDING":
		if row["expiresAt"].(int64) <= now() {
			return nil, reject(409, "操作提案已过期，请重新生成")
		}
	default:
		return nil, reject(409, "此提案已处理")
	}
	var collision bool
	if err = q.row("select exists(select 1 from execution_flow_runs where project_id=? and created_by=? and idempotency_key=?)", in.project, q.user.ID, in.key).Scan(&collision); err != nil {
		return nil, err
	}
	if collision {
		return nil, agentFlowDrift()
	}
	plan, prepared, fresh, err := r.prepare(q, in, stored)
	if err != nil {
		return nil, err
	}
	if r.grant(prepared, fresh) != r.snapshot {
		return nil, agentFlowDrift()
	}
	run := uuid.NewString()
	if err = q.insertControlRun(*in, plan, run); err != nil {
		return nil, err
	}
	receipt = object{"id": run, "projectId": in.project, "flowId": in.flowID, "version": in.version, "flowName": fresh["flowName"], "status": "QUEUED"}
	fresh["graphRun"] = receipt
	stamp := now()
	res, err := q.exec(`update ai_action_proposals set status='APPROVED',confirmed_at=?,confirmed_by=?,preview_json=?
		where id=? and created_by=? and conversation_id=? and status='PENDING' and expires_at>?`, stamp, q.user.ID, encode(fresh), r.id, q.user.ID, r.conversation, stamp)
	if err != nil {
		return nil, err
	}
	if n, e := res.RowsAffected(); e != nil || n != 1 {
		return nil, agentFlowDrift()
	}
	if err = q.audit("ai.proposal.confirm", "ai_proposal", r.id, object{"graphRunId": run, "automatic": false}); err != nil {
		return nil, err
	}
	content := object{"text": encode(object{"status": "GRAPH_RUN_CREATED", "proposalId": r.id, "graphRun": receipt}), "name": agentFlowTool, "accessKey": r.access}
	if err = q.addChatMessage(uuid.NewString(), r.conversation, "TOOL", content, encode(object{"Kind": "tool-turn-v1", "Mode": r.c.mode})); err != nil {
		return nil, err
	}
	// Only the graph worker may advance this run, after the transaction commits.
	row["status"], row["preview"] = "APPROVED", fresh
	return object{"proposal": row, "graphRun": receipt}, nil
}
