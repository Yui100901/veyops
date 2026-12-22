package control

import (
	"encoding/json"
	"slices"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/google/uuid"
)

// The browser may choose placement and service addresses. The operations,
// targets, commands and resource definitions only come from the reviewed receipt.
func (q *request) applyAgentGraph() (any, error) {
	body, err := q.body("conversationId", "messageId", "expectedRevision", "positions", "addresses")
	if err != nil {
		return nil, err
	}
	conversation, message := field(body, "conversationId"), field(body, "messageId")
	if !agentPolicyID(conversation) || !agentPolicyID(message) {
		return nil, reject(400, "请选择本人会话中的执行链草稿")
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	c, err := q.ownedConversation(conversation)
	if err != nil {
		return nil, err
	}
	rows, err := q.rows(`select m.content_json,m.tool_call_json,c.resources_json from ai_messages m
        join ai_conversations c on c.id=m.conversation_id where m.id=? and c.id=? and c.user_id=? and m.role='TOOL'`, message, conversation, q.user.ID)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, reject(404, "未找到该会话中的草稿")
	}
	r := rows[0]
	meta, err := parseObject(r["tool_call_json"])
	if err != nil {
		return nil, err
	}
	content, err := parseObject(r["content_json"])
	if err != nil {
		return nil, err
	}
	access, err := q.historyGrants(c.page, c.project)
	if err != nil {
		return nil, err
	}
	raw := field(r, "resources_json")
	if meta["Kind"] != "tool-receipt-v1" || meta["Tool"] != draftGraphTool || meta["State"] != "done" || meta["Mode"] != c.mode ||
		meta["Access"] != access.key || meta["ResourcesHash"] != tokenHash(raw) || content["accessKey"] != access.key || content["name"] != draftGraphTool {
		return nil, reject(403, "草稿回执与当前会话权限不符，请重新生成")
	}
	var refs []object
	if err = json.Unmarshal([]byte(raw), &refs); err != nil {
		return nil, err
	}
	for _, ref := range refs {
		if err = q.checkChatResource(c, ref); err != nil {
			return nil, err
		}
	}
	proposal, err := parseObject(content["text"])
	project := q.graphProject()
	if err != nil || proposal["type"] != "PROJECT_GRAPH" || proposal["draftOnly"] != true || proposal["projectId"] != project {
		return nil, reject(400, "请选择当前项目的执行链草稿")
	}
	scopes, err := q.proposalScopes()
	if err != nil {
		return nil, err
	}
	if _, err = q.exec("update projects set updated_at=updated_at where id=? and deleted_at is null", project); err != nil {
		return nil, err
	}
	grant, err := q.agentGraphGrant(project, c, obj(proposal["binding"]), scopes)
	if err != nil {
		return nil, err
	}
	if grant.key != proposal["resourceKey"] {
		return nil, reject(409, "草稿关联的资源或凭据已变化，请重新生成")
	}
	definition := obj(proposal["definition"])
	rules := items(definition["triggers"])
	if len(rules) > 0 && q.user.Role != "ADMIN" {
		return nil, reject(403, "只有管理员可以保存触发规则")
	}
	binding := selectionHash(body)
	if applied := obj(meta["GraphApplied"]); applied != nil {
		if meta["GraphRequest"] != binding {
			return nil, reject(409, "该提案已经采用，请打开现有草稿")
		}
		return applied, nil
	}
	row, err := q.graphRow()
	if err != nil {
		return nil, err
	}
	if err = checkGraphRevision(row, body); err != nil {
		return nil, err
	}
	stored, err := parseObject(row["draft_json"])
	if err != nil {
		return nil, err
	}
	if graphdraft.PresentStored(stored) || at(stored, "canvas", "model") != "FLOW_V2" {
		return nil, reject(409, "请先复核并保存现有执行图草稿")
	}
	fragment, err := q.materializeAgentFlow(project, definition, body)
	if err != nil {
		return nil, err
	}
	checks, err := q.recheckDraft(project, definition, fragment, obj(proposal["binding"]))
	if err != nil {
		return nil, err
	}
	canvas := obj(stored["canvas"])
	for _, k := range []string{"nodes", "edges", "endpoints"} {
		canvas[k] = append(items(canvas[k]), items(fragment[k])...)
	}
	merged, err := graphdraft.DraftFields(object{"canvas": canvas})
	if err != nil {
		return nil, graphIssue(err)
	}
	if issues := q.stepIssues(merged, false); len(issues) > 0 {
		return nil, graphCandidateRejected(issues[0])
	}
	def, err := graphdraft.Compile(merged, false)
	if err != nil {
		return nil, graphIssue(err)
	}
	revision := row["revision"].(int64) + 1
	res, err := q.exec("update execution_graphs set revision=?,draft_json=?,updated_at=? where id=? and revision=?", revision, encode(def), now(), row["id"], row["revision"])
	if err != nil {
		return nil, err
	}
	if count, _ := res.RowsAffected(); count != 1 {
		return nil, reject(409, "草稿已变化，请刷新后重试")
	}
	start := at(items(fragment["endpoints"])[0], "startId")
	applied := object{"revision": revision, "startId": start}
	if len(checks) > 0 {
		applied["requirements"] = checks
	}
	if len(rules) > 0 {
		saved, err := q.saveDraftRules(rules, revision, fragment)
		if err != nil {
			return nil, err
		}
		applied["triggers"] = saved
	}
	meta["GraphApplied"], meta["GraphRequest"] = applied, binding
	res, err = q.exec("update ai_messages set tool_call_json=? where id=? and conversation_id=? and tool_call_json=?", encode(meta), message, conversation, r["tool_call_json"])
	if err != nil {
		return nil, err
	}
	if count, _ := res.RowsAffected(); count != 1 {
		return nil, reject(409, "提案回执已变化")
	}
	if err = q.audit("execution_graph.ai_append", "execution_graph", row["id"], object{"projectId": project, "revision": revision, "startId": start, "messageId": message}); err != nil {
		return nil, err
	}
	return applied, nil
}

func (q *request) materializeAgentFlow(project string, d, body object) (object, error) {
	canvas := obj(d["canvas"])
	pairs := items(canvas["endpoints"])
	invalid := reject(400, "执行链草稿无效，请重新生成")
	if canvas["model"] != "FLOW_V2" || len(pairs) < 1 || len(pairs) > 7 || len(items(canvas["templates"])) != 0 {
		return nil, invalid
	}
	nodes := items(canvas["nodes"])
	start := findObject(nodes, "id", field(obj(pairs[0]), "startId"))
	end := findObject(nodes, "id", field(obj(pairs[0]), "endId"))
	if start["type"] != "START" || end["type"] != "END" || start["id"] != d["startId"] {
		return nil, invalid
	}
	if positions := obj(body["positions"]); body["positions"] != nil {
		if len(positions) != len(nodes) {
			return nil, invalid
		}
		for _, v := range nodes {
			p := obj(positions[field(obj(v), "id")])
			if p == nil {
				return nil, invalid
			}
			obj(v)["position"] = p
		}
	}
	config := obj(start["start"])
	svc := field(obj(config["release"]), "serviceId")
	if proposal := obj(d["proposedService"]); proposal != nil {
		if svc == "" || proposal["id"] != svc {
			return nil, invalid
		}
		input := object{"name": proposal["name"], "slug": proposal["slug"], "serviceType": proposal["serviceType"]}
		if body["addresses"] != nil {
			input["addresses"] = body["addresses"]
		}
		saved, err := q.saveProjectService(project, "", input)
		if err != nil {
			return nil, err
		}
		for _, v := range nodes {
			release := obj(at(v, "start", "release"))
			if release["serviceId"] == svc {
				release["serviceId"] = saved["id"]
			}
		}
		svc = field(saved, "id")
	} else if body["addresses"] != nil {
		return nil, invalid
	}
	outputs := items(at(end, "finish", "artifacts"))
	remap := map[string]string{}
	for _, raw := range items(d["proposedArtifacts"]) {
		artifact := obj(raw)
		ref := field(artifact, "id")
		declared := findObject(outputs, "artifactDefinitionId", ref) != nil
		if artifact["source"] == "RUN_PARAMETER" {
			declared = findObject(items(config["artifacts"]), "artifactDefinitionId", ref)["source"] == "RUN_PARAMETER"
		}
		if !agentPolicyID(ref) || remap[ref] != "" || !declared {
			return nil, invalid
		}
		links := []string{}
		if svc != "" {
			links = append(links, svc)
		}
		for _, v := range nodes {
			consumer := obj(at(v, "start"))
			service := field(obj(consumer["release"]), "serviceId")
			if service != "" && !slices.Contains(links, service) && findObject(items(consumer["artifacts"]), "artifactDefinitionId", ref) != nil {
				links = append(links, service)
			}
		}
		id := uuid.NewString()
		if err := q.insertDefinition(project, id, artifact, links); err != nil {
			return nil, err
		}
		remap[ref] = id
	}
	for _, node := range nodes {
		for _, key := range []string{"start", "finish"} {
			for _, v := range items(at(node, key, "artifacts")) {
				a := obj(v)
				if id := remap[field(a, "artifactDefinitionId")]; id != "" {
					a["artifactDefinitionId"] = id
				}
			}
		}
	}
	_, issues, err := q.compileGraphCandidate(object{"canvas": canvas}, true)
	if err != nil {
		return nil, err
	}
	if len(issues) > 0 {
		return nil, graphCandidateRejected(issues[0])
	}
	return canvas, nil
}
