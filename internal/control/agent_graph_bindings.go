package control

import (
	"fmt"
	"slices"
	"strings"
)

// Build the complete read set, including branches and downstream targets.
// The immutable receipt is re-authorized against the same read set at adoption.
func draftBindings(args object, hosts, sets, outputs []string) (object, error) {
	for k, max := range map[string]int{"artifactInputs": 20, "additionalSources": 19, "triggers": 8, "downstream": 6} {
		if !optionalDraftList(args, k, max) {
			return nil, draftInputHint(k + " 需要长度不超过工具约定的列表。")
		}
	}
	repo := field(args, "repositoryId")
	extra := []string{}
	for _, v := range items(args["additionalSources"]) {
		o := obj(v)
		id := field(o, "repositoryId")
		if repo == "" || !known(o, "repositoryId", "ref") || !agentPolicyID(id) || repo == id || slices.Contains(extra, id) {
			return nil, draftInputHint("首仓用 repositoryId，其他不同的仓库用 additionalSources，每项只填 repositoryId 和可选的 ref。")
		}
		extra = append(extra, id)
	}
	defs := slices.Clone(outputs)
	seen := map[string]bool{}
	fixed := []object{}
	for _, raw := range items(args["artifactInputs"]) {
		x := obj(raw)
		id, source := field(x, "artifactDefinitionId"), field(x, "source")
		if !known(x, "artifactDefinitionId", "source", "artifactId") || !agentPolicyID(id) || seen[id] || !slices.Contains([]string{"RUN_PARAMETER", "FIXED", "UPSTREAM", "CURRENT"}, source) {
			return nil, draftInputHint("artifactInputs 需要已登记的 artifactDefinitionId 和来源 RUN_PARAMETER、FIXED、UPSTREAM 或 CURRENT，同一定义只引用一次。")
		}
		seen[id] = true
		if source == "FIXED" {
			if !agentPolicyID(field(x, "artifactId")) {
				return nil, draftInputHint("FIXED 必须给出已存在的版本 artifactId。运行时选择用 RUN_PARAMETER。")
			}
			fixed = append(fixed, selectFields(x, "artifactDefinitionId", "artifactId"))
		} else if x["artifactId"] != nil {
			return nil, draftInputHint("只有 FIXED 可以传 artifactId。")
		}
		if source != "CURRENT" && slices.Contains(outputs, id) {
			return nil, draftInputHint("历史或上游输入不能同时登记成本次产物，请从 artifactIds 移除该项。")
		}
		if !slices.Contains(defs, id) {
			defs = append(defs, id)
		}
	}
	upstream := []string{}
	for _, v := range items(args["triggers"]) {
		o := obj(v)
		if o["kind"] == "UPSTREAM" {
			id := field(o, "upstreamFlowId")
			if !flowPath.MatchString(id) {
				return nil, draftInputHint("UPSTREAM 需要项目中已有的 upstreamFlowId。上游尚不存在时请省略该规则并说明待绑定。")
			}
			if !slices.Contains(upstream, id) {
				upstream = append(upstream, id)
			}
		}
	}
	services := []string{}
	targets := slices.Clone(hosts)
	for i, v := range items(args["downstream"]) {
		child := obj(v)
		if !known(child, "name", "serverIds", "serviceId", "artifactSlugs", "deployCommand", "postDeployChecks") || !draftName(child) || len(items(child["artifactSlugs"])) < 1 || len(items(child["artifactSlugs"])) > 20 {
			return nil, draftInputHint("downstream 每项需要名称、来自本次输出的 artifactSlugs、部署命令 deployCommand，可选已登记的服务和服务器。")
		}
		if err := checkDraftCommand(child, "deployCommand", fmt.Sprintf("downstream[%d].", i)); err != nil {
			return nil, err
		}
		ids, err := agentGraphIDs(child, "serverIds")
		if err != nil {
			return nil, draftInputHint("下游 serverIds 需要已登记的服务器 UUID 数组。")
		}
		for _, id := range ids {
			if !slices.Contains(targets, id) {
				targets = append(targets, id)
			}
		}
		if child["serviceId"] != nil {
			id := field(child, "serviceId")
			if !agentPolicyID(id) {
				return nil, draftInputHint("下游 serviceId 需为已有项目服务 UUID。")
			}
			if !slices.Contains(services, id) {
				services = append(services, id)
			}
		}
	}
	if len(targets) > 100 {
		return nil, draftInputHint("所有入口最多选择 100 台不同服务器。")
	}
	b := object{"serviceId": field(args, "serviceId"), "repositoryId": repo, "environmentSetIds": sets, "artifactIds": defs, "serverIds": targets}
	if len(fixed) > 0 {
		b["fixedArtifacts"] = fixed
	}
	if len(upstream) > 0 {
		b["upstreamFlows"] = upstream
	}
	if len(extra) > 0 {
		b["otherRepositories"] = extra
	}
	if len(services) > 0 {
		b["otherServices"] = services
	}
	return parseObject(encode(b))
}

func (q *request) bindDraftInputs(project string, c ownedConversation, b, snapshot object, scopes map[string]proposalScope) error {
	fixed := items(b["fixedArtifacts"])
	if len(fixed) > 0 {
		ids := []string{}
		for _, raw := range fixed {
			ids = append(ids, field(obj(raw), "artifactId"))
		}
		rows, err := q.rows(`select id,artifact_definition_id,physical_key,checksum,image_digest,graph_run_id from artifacts
    where project_id=? and lifecycle_state='ACTIVE' and temporary_root_id is null and pruned_at is null and archive_deleted_at is null
    and id in (`+q.listParam()+") order by id", project, encode(ids))
		if err != nil {
			return err
		}
		if len(rows) != len(fixed) {
			return errMissingDraftVersion
		}
		valid := map[string]string{}
		for _, v := range rows {
			valid[field(v, "id")] = field(v, "artifact_definition_id")
		}
		for _, v := range fixed {
			if valid[field(obj(v), "artifactId")] != field(obj(v), "artifactDefinitionId") {
				return errMissingDraftVersion
			}
		}
		if b["sameBuild"] == true {
			run := field(rows[0], "graph_run_id")
			if run == "" || slices.ContainsFunc(rows, func(row object) bool { return field(row, "graph_run_id") != run }) {
				return errMixedDraftVersions
			}
		}
		snapshot["fixedArtifacts"] = rows
	}
	if flows := items(b["upstreamFlows"]); len(flows) > 0 {
		if err := checkToolScope(scopes, "list_execution_flows", project, nil, nil); err != nil {
			return err
		}
		def, err := q.triggerDefinition(project, 0, true)
		if err != nil {
			return err
		}
		refs := []object{}
		for _, v := range flows {
			id, _ := v.(string)
			flow, err := triggerFlow(def, id)
			if err != nil {
				return errMissingDraftUpstream
			}
			if !visibleAgentFlow(flow, c.page) {
				return reject(403, "上游入口超出会话授权范围")
			}
			refs = append(refs, flow)
		}
		snapshot["upstreamFlows"] = refs
	}
	return nil
}

var errMixedDraftVersions = reject(409, "历史版本缺少共同的构建来源，请重新核对")
var errMissingDraftVersion = reject(409, "固定版本已不可用或不属于所选产物，请重新选择")
var errMissingDraftUpstream = reject(409, "上游入口不在当前草稿中，请先核对上游")

func visibleAgentFlow(flow, page object) bool {
	start := findObject(items(flow["nodes"]), "type", "START")
	if page["serviceId"] != nil && page["serviceId"] != at(start, "start", "release", "serviceId") {
		return false
	}
	if page["repositoryId"] != nil && findObject(items(at(start, "start", "sources")), "repositoryId", field(page, "repositoryId")) == nil {
		return false
	}
	return true
}

// Pin inspected source snapshots for ordinary runs. Only a branch-driven
// trigger may track the exact branch inspected in this turn. A commit-pinned
// page or explicit commit analysis never becomes a moving branch.
func (turn *chatTurn) draftSources(q *request, args, def object) ([]object, error) {
	repo := field(args, "repositoryId")
	if repo == "" {
		return nil, nil
	}
	sources := []object{selectFields(args, "repositoryId", "ref")}
	for _, v := range items(args["additionalSources"]) {
		sources = append(sources, obj(v))
	}
	tracking := map[string]string{}
	for _, v := range items(args["triggers"]) {
		rule := obj(v)
		if !draftSourceRule(rule) {
			continue
		}
		id := field(rule, "repositoryId")
		if id == "" {
			if len(sources) != 1 {
				return nil, draftInputHint("多仓推送或轮询须为每条规则指定 repositoryId。")
			}
			id = repo
		}
		branch := strings.TrimPrefix(field(rule, "ref"), "refs/heads/")
		if prev := tracking[id]; prev != "" && branch != "" && prev != branch {
			return nil, draftInputHint("同一入口的同一仓库只能跟踪一个分支。")
		}
		if branch == "" {
			branch = tracking[id]
		}
		tracking[id] = branch
	}
	evidenceNotes := []object{}
	for i, src := range sources {
		id := field(src, "repositoryId")
		if i == 0 {
			src["id"] = "source"
		} else {
			src["id"] = "source-" + id
		}
		branch, auto := tracking[id]
		ref := obj(src["ref"])
		if src["ref"] != nil && (!known(ref, "kind", "value") || !stringField(ref, "value", 1, 255, false)) {
			return nil, draftInputHint("ref 请传 kind 和 value，默认分支可省略。")
		}
		sha := field(turn.page, "commitSha")
		evidence := turn.analyzed[id]
		if auto {
			var err error
			evidence, branch, err = turn.triggerEvidence(id, branch, ref, len(sources) == 1)
			if err != nil {
				return nil, err
			}
		}
		if evidence.sha != "" {
			current, err := turn.repositoryGrant(q, object{"projectId": args["projectId"], "repositoryId": id, "commitSha": evidence.sha})
			if err != nil {
				return nil, err
			}
			if current.revision != evidence.revision {
				return nil, reject(409, "仓库或凭据已变化，请重新分析")
			}
			if auto && sha == "" && evidence.branch != "" {
				if branch != "" && branch != evidence.branch {
					return nil, draftInputHint("分支触发须使用已分析的同一分支，或先分析希望跟踪的分支。")
				}
				branch = evidence.branch
				evidenceNotes = append(evidenceNotes, object{"repositoryId": id, "branch": branch, "commitSha": evidence.sha})
			} else {
				sha = evidence.sha
			}
		}
		if auto {
			if sha != "" || ref != nil && (ref["kind"] != "BRANCH" || branch != "" && ref["value"] != branch) {
				return nil, draftInputHint("轮询和推送需要一致的分支来源，不能覆盖固定提交。请省略已分析分支的 ref，或另开未固定提交的会话。")
			}
			if branch != "" {
				src["ref"] = object{"kind": "BRANCH", "value": branch}
			}
		} else if sha != "" {
			if src["ref"] != nil && (ref["kind"] != "COMMIT" || ref["value"] != sha) {
				if !turn.canvasLocksRef(id, ref) {
					return nil, draftInputHint("该仓库已锁定提交。省略 ref 即可沿用本轮分析的提交，不能再改用分支或标签。")
				}
				// Preserve the inspected SHA, never turn a pinned checkout into
				// a floating branch. A different ref needs its own evidence.
				if ref["kind"] != "BRANCH" || field(turn.page, "commitSha") != "" || evidence.branch == "" {
					return nil, draftInputHint("画布所选版本与固定提交冲突。请在画布选择同一提交，或在未固定提交的会话中重新分析所选版本。")
				}
				if ref["value"] != evidence.branch || evidence.sha != sha {
					return nil, draftInputHint("画布所选分支与本轮分析不一致。请用 advise_project 重新分析所选仓库和分支，或返回画布调整分支。")
				}
			}
			src["ref"] = object{"kind": "COMMIT", "value": sha}
		}
	}
	if len(evidenceNotes) > 0 {
		def["trackedBranches"] = evidenceNotes
	}
	return sources, nil
}
