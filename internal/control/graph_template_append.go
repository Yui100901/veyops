package control

import (
	"errors"
	"fmt"
	"slices"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/go-chi/chi/v5"
)

func (a *API) builtinTemplateRoutes(r chi.Router) {
	const path = graphPrefix + "/draft/templates/"
	a.direct(r, "GET", path+"catalog", 200, signed, func(q *request) (any, error) {
		if _, err := q.graphRow(); err != nil {
			return nil, err
		}
		ws, err := q.workspaceState(q.graphProject())
		if err != nil {
			return nil, err
		}
		if !ws.Delivery {
			return []object{}, nil
		}
		return flowTemplateCatalog(), nil
	})
	a.direct(r, "POST", path+"preview", 200, operator, readSnapshot(operator, func(q *request) (any, error) {
		return q.builtinTemplate(false)
	}))
	a.route(r, "POST", path+"append", 201, operator, func(q *request) (any, error) {
		return q.builtinTemplate(true)
	})
}

func (q *request) checkDeliveryTemplate() error {
	ws, e := q.workspaceState(q.graphProject())
	if e != nil {
		return e
	}
	if !ws.Delivery {
		return reject(409, "项目未启用构建与发布，内置交付模板不可用")
	}
	return nil
}

// Rebuild from the declared choices under the writer lock. Neither the
// generated node IDs nor any rules posted by a preview client are trusted.
func (q *request) builtinTemplate(save bool) (any, error) {
	b, err := q.body("expectedRevision", "templateId", "parameters", "previewKey")
	if err != nil {
		return nil, err
	}
	if save {
		if err = q.graphLock(); err != nil {
			return nil, err
		}
		if _, err = q.exec("update projects set updated_at=updated_at where id=? and deleted_at is null", q.graphProject()); err != nil {
			return nil, err
		}
	}
	row, err := q.graphRow()
	if err != nil {
		return nil, err
	}
	if err = q.checkDeliveryTemplate(); err != nil {
		return nil, err
	}
	if err = checkGraphRevision(row, b); err != nil {
		return nil, err
	}
	args := obj(b["parameters"])
	if args == nil || args["projectId"] != nil || args["templateId"] != nil || args["newService"] != nil || args["newArtifacts"] != nil {
		return nil, reject(400, "请选择当前项目已登记的资源并填写模板参数")
	}
	if q.user.Role != "ADMIN" && len(items(args["triggers"]))+len(items(args["downstream"])) > 0 {
		return nil, reject(403, "采用带触发器的模板需要管理员权限")
	}
	if (b["templateId"] == "BUILD_DISTRIBUTE" || b["templateId"] == "SPLIT_DEPLOY") && len(items(args["serverIds"])) != 1 {
		return nil, reject(400, "请选择一台构建服务器")
	}
	if b["templateId"] == "FROM_UPSTREAM" {
		rules := items(args["triggers"])
		if len(rules) != 1 || field(obj(rules[0]), "upstreamFlowId") == "" || len(items(args["serverIds"])) == 0 {
			return nil, reject(400, "请选择已有上游入口及下游部署服务器")
		}
	}
	for i, child := range items(args["downstream"]) {
		if len(items(at(child, "serverIds"))) == 0 {
			return nil, reject(400, fmt.Sprintf("请选择第 %d 路下游的部署服务器", i+1))
		}
	}
	args["projectId"], args["templateId"] = q.graphProject(), b["templateId"]
	choices := selectionHash(args)
	if err = prepareFlowTemplate(args); err != nil {
		return nil, reject(400, err.Error())
	}
	// A manual editor request has no model, conversation, inferred target or
	// AI policy. Standard operator, resource and admin-only rule checks apply.
	turn := chatTurn{project: q.graphProject()}
	out, err := turn.graphSuggestion(q, args, nil)
	if err != nil {
		var hint draftInputHint
		if errors.As(err, &hint) {
			return nil, reject(400, hint.Error())
		}
		return nil, err
	}
	def, err := parseObject(encode(out["definition"]))
	if err != nil {
		return nil, err
	}
	fragment := obj(def["canvas"])
	_, issues, err := q.compileGraphCandidate(object{"canvas": fragment}, true)
	if err != nil {
		return nil, err
	}
	if len(issues) > 0 {
		return nil, graphCandidateRejected(issues[0])
	}
	review, err := q.templateTargetReview(fragment, items(def["triggers"]))
	if err != nil {
		return nil, err
	}
	key := selectionHash([]any{q.user.ID, row["revision"], choices, out["resourceKey"], review})
	if !save {
		def["targetReview"] = review
		def["previewKey"] = key
		return def, nil
	}
	if b["previewKey"] != key {
		return nil, reject(409, "模板参数或关联资源已变化，请重新预览")
	}
	result, err := q.appendTemplateFragment(row, fragment, items(def["triggers"]))
	if err != nil {
		return nil, err
	}
	return result, q.audit("execution_graph.template_append", "execution_graph", row["id"], object{
		"projectId": q.graphProject(), "templateId": b["templateId"], "revision": result["revision"], "startId": result["startId"],
	})
}

// Review only the selected target IDs. Never disclose the identities of
// unrelated environments, reviewers, hosts or the underlying credentials.
// A draft review is not a grant. Admission repeats all authorization checks.
func (q *request) templateTargetReview(fragment object, rules []any) ([]object, error) {
	boundaries, err := q.productionBoundaries()
	if err != nil {
		return nil, err
	}
	protected := protectedServerIDs(boundaries)
	var ids []string
	automatic := map[string]bool{}
	for _, raw := range items(fragment["nodes"]) {
		n := obj(raw)
		if n["type"] != "START" {
			continue
		}
		for _, srv := range items(at(n, "start", "execution", "serverIds")) {
			id, _ := srv.(string)
			if id != "" {
				ids = append(ids, id)
				automatic[id] = automatic[id] || len(rules) > 0
			}
		}
	}
	if len(ids) == 0 {
		return []object{}, nil
	}
	slices.Sort(ids)
	rows, err := q.rows(`select s.id,case when s.automatic_execution_credential_nonce=c.nonce and c.status='ACTIVE' and s.is_active=1 then 1 else 0 end as granted from servers s join credentials c on c.id=s.credential_id where s.id in (`+q.listParam()+`) order by s.id`, encode(slices.Compact(ids)))
	if err != nil {
		return nil, err
	}
	out := make([]object, 0, len(rows))
	for _, row := range rows {
		id := field(row, "id")
		out = append(out, object{"serverId": id, "protected": protected[id], "automaticGrantRequired": automatic[id] && row["granted"] != int64(1)})
	}
	return out, nil
}

// Called inside the same transaction as resource checks and rule writes.
// A new revision fences duplicate requests, including concurrent submissions.
func (q *request) appendTemplateFragment(row, fragment object, rules []any) (object, error) {
	stored, err := unmarshalGraph(field(row, "draft_json"))
	if err != nil {
		return nil, err
	}
	if graphdraft.PresentStored(stored) || at(stored, "canvas", "model") != "FLOW_V2" {
		return nil, reject(409, "请先复核并保存现有执行图草稿")
	}
	if fragment["model"] != "FLOW_V2" || len(items(fragment["endpoints"])) == 0 || len(items(fragment["templates"])) > 0 {
		return nil, reject(400, "请选择包含执行入口的简化模板")
	}
	canvas := obj(stored["canvas"])
	offset := float64(0)
	names := map[string]bool{}
	for _, n := range items(canvas["nodes"]) {
		y, _ := at(n, "position", "y").(float64)
		offset = max(offset, y+180)
		if at(n, "type") == "START" {
			names[field(obj(n), "name")] = true
		}
	}
	for _, raw := range items(fragment["nodes"]) {
		node := obj(raw)
		if p := obj(node["position"]); p != nil {
			y, _ := p["y"].(float64)
			p["y"] = y + offset
		}
		if node["type"] == "START" {
			base := field(node, "name")
			name := base
			for i := 2; names[name]; i++ {
				suffix := fmt.Sprintf("（%d）", i)
				r := []rune(base)
				name = string(r[:min(len(r), 100-len([]rune(suffix)))]) + suffix
			}
			node["name"], names[name] = name, true
		}
	}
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
	if count, err := res.RowsAffected(); err != nil || count != 1 {
		return nil, reject(409, "草稿已变化，请刷新后重试")
	}
	start := at(items(fragment["endpoints"])[0], "startId")
	result := object{"revision": revision, "startId": start}
	if len(rules) > 0 {
		saved, err := q.saveDraftRules(rules, revision, fragment)
		if err != nil {
			return nil, err
		}
		result["triggers"] = saved
	}
	return result, nil
}
