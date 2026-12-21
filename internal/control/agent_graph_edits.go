package control

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

var draftEdit = regexp.MustCompile(`^基于草稿 ([0-9a-f-]{36}) 只改 (buildCommand|deployCommand|ref|serverIds|serviceId|artifactInputs|triggers)(?: ([0-9a-f-]{36}))?，`)
var draftFillGaps = regexp.MustCompile(`^基于草稿 ([0-9a-f-]{36}) 修复缺项，`)
var chosenBuiltin = regexp.MustCompile(`^按内置模板「([A-Z_]+)」为项目 ([a-f0-9-]{36}) 起草执行链`)

// A follow-up is anchored to one of the user's own successful receipts. The
// browser supplies neither the old parameters nor the permission snapshot.
func (turn *chatTurn) editableDraft(q *request, id string, scopes map[string]proposalScope) (object, error) {
	denied := reject(403, "该草稿不可用，请重新核对会话和资源权限")
	if !agentPolicyID(id) || turn.scope.Conversation == "" || turn.scope.Access == "" || turn.scope.Actor != q.user.ID {
		return nil, denied
	}
	rows, err := q.rows(`select m.content_json,m.tool_call_json from ai_messages m join ai_conversations c on c.id=m.conversation_id where m.id=? and m.role='TOOL' and c.id=? and c.user_id=?`, id, turn.scope.Conversation, q.user.ID)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, denied
	}
	meta, e1 := parseObject(rows[0]["tool_call_json"])
	content, e2 := parseObject(rows[0]["content_json"])
	if e1 != nil || e2 != nil || meta["Kind"] != "tool-receipt-v1" || meta["State"] != "done" || meta["Tool"] != draftGraphTool || meta["Access"] != turn.scope.Access || meta["ResourcesHash"] != tokenHash(turn.scope.Resources) || meta["Mode"] != turn.scope.Mode || content["accessKey"] != turn.scope.Access || content["name"] != draftGraphTool {
		return nil, denied
	}
	prev, err := parseObject(content["text"])
	if err != nil || prev["type"] != "PROJECT_GRAPH" || prev["draftOnly"] != true {
		return nil, denied
	}
	grant, err := q.agentGraphGrant(field(prev, "projectId"), ownedConversation{page: turn.page, project: turn.project}, obj(prev["binding"]), scopes)
	if err != nil {
		return nil, err
	}
	if grant.key != prev["resourceKey"] {
		return nil, reject(409, "原草稿引用的资源已变化，请重新生成草稿")
	}
	return prev, nil
}

func patchDraftField(args, prev object, key, target string) error {
	base := obj(at(prev, "definition", "templateAdvice", "parameters"))
	if base == nil || base["projectId"] != args["projectId"] || base["projectId"] != prev["projectId"] {
		return draftInputHint("请在相同项目中选择支持局部修改的草稿。")
	}
	v, ok := args[key]
	if !ok || v == nil {
		return draftInputHint("仅更新选中的 " + key + "，请提交该字段的新值。")
	}
	if key == "artifactInputs" {
		next := findObject(items(v), "artifactDefinitionId", target)
		old := findObject(items(base[key]), "artifactDefinitionId", target)
		if target == "" || next == nil || old == nil || !agentPolicyID(target) || next["source"] != "FIXED" && next["source"] != "RUN_PARAMETER" {
			return draftInputHint("仅可改动选中产物的历史版本，须沿用原 artifactDefinitionId。")
		}
		clear(old)
		maps.Copy(old, next)
	} else {
		if target != "" {
			return draftInputHint("请选择要修改的一项参数。")
		}
		if key == "serviceId" {
			delete(base, "newService")
		}
		base[key] = v
	}
	clear(args)
	maps.Copy(args, base)
	if id := at(prev, "definition", "templateAdvice", "id"); id != nil {
		args["templateId"] = id
	}
	return nil
}

// A canvas selection can only narrow a draft. Never import scripts, arbitrary
// fields or secrets from the prompt. Standard grant and shape checks still run.
func (turn *chatTurn) selectedTemplate(args object) error {
	chosen := chosenBuiltin.FindStringSubmatch(turn.text)
	if chosen == nil {
		return nil
	}
	if args["projectId"] != chosen[2] || args["templateId"] != nil && args["templateId"] != chosen[1] {
		return draftInputHint("请保留画布所选的项目和模板。如有冲突，说明冲突并让用户调整模板。")
	}
	args["templateId"] = chosen[1]
	locked, err := turn.templateSelection()
	if err != nil {
		return err
	}
	for k, v := range locked {
		if k == "downstream" {
			if len(items(v)) != len(items(args[k])) {
				return draftInputHint("请保留画布中已选的下游数量和目标。")
			}
			for i, child := range items(v) {
				out := obj(items(args[k])[i])
				if out == nil || !known(obj(child), "serviceId", "serverIds", "artifactSlugs") {
					return draftInputHint("请核对下游参数。")
				}
				maps.Copy(out, obj(child))
			}
		} else {
			args[k] = v
		}
	}
	return nil
}

func (turn *chatTurn) templateSelection() (object, error) {
	for line := range strings.Lines(turn.text) {
		str, found := strings.CutPrefix(line, "画布已选参数 ")
		if !found {
			continue
		}
		locked, err := parseObject(strings.TrimSpace(str))
		if err != nil || !known(locked, "repositoryId", "ref", "serviceId", "serverIds", "environmentSetIds", "artifactIds", "artifactInputs", "downstream", "triggers", "additionalSources") {
			return nil, draftInputHint("画布参数无效，请重新选择模板。")
		}
		return locked, nil
	}
	return nil, nil
}

// Only the canvas may have forced this exact source back into the tool
// request. A model-supplied floating ref is still rejected after analysis.
func (turn *chatTurn) canvasLocksRef(repo string, ref object) bool {
	if !chosenBuiltin.MatchString(turn.text) {
		return false
	}
	selected, err := turn.templateSelection()
	if err != nil || selected == nil {
		return false
	}
	matches := func(source object) bool {
		return source["repositoryId"] == repo && at(source, "ref", "kind") == ref["kind"] && at(source, "ref", "value") == ref["value"]
	}
	if matches(selected) {
		return true
	}
	return slices.ContainsFunc(items(selected["additionalSources"]), func(v any) bool { return matches(obj(v)) })
}

var noDraftDefault = regexp.MustCompile(`不|禁止|别|勿|无需|仅部署|只部署|历史|回滚|上游|外部|指定仓库|指定服务`)

func (turn *chatTurn) fillDraftResources(q *request, args, advice object, scopes map[string]proposalScope) error {
	project := field(args, "projectId")
	if !agentPolicyID(project) || turn.project != "" && turn.project != project || project == systemProject || q.user.Role != "ADMIN" && q.user.Role != "OPERATOR" {
		return nil
	}
	for _, name := range []string{"get_project", "list_project_resources", draftGraphTool} {
		if checkToolScope(scopes, name, project, nil, nil) != nil {
			return nil
		}
	}
	if err := q.project(project); err != nil {
		return err
	}
	action := "get_project"
	if strings.Contains(turn.text, "产物") && field(turn.page, "kind") == "" {
		action = "list_project_resources"
	}
	data, err := turn.projectTool(q, project, action, scopes)
	if err != nil {
		return err
	}
	choices := obj(data)
	var labels, pending []string
	if args["templateId"] != nil {
		labels = append(labels, "按所选模板展开")
	}
	// Restrict defaults to an affirmative, unambiguous project release. Never
	// turn "only deploy", history, an unknown named resource or a negative
	// clause into an extra checkout or production binding.
	simple := strings.Contains(turn.text, "站点") || strings.Contains(turn.text, "这个项目") || strings.Contains(turn.text, "当前项目") || strings.Contains(turn.text, "画布已选参数")
	explicit := draftResourceName.FindAllStringSubmatch(turn.text, 40)
	for _, spec := range []struct {
		kind, field, label string
		relevant           bool
	}{
		{"repositories", "repositoryId", "仓库", args["buildCommand"] != nil || args["dockerfilePath"] != nil || len(items(args["parallel"])) > 0},
		{"services", "serviceId", "服务", args["deployCommand"] != nil && args["newService"] == nil},
	} {
		if !spec.relevant {
			continue
		}
		rows, _ := choices[spec.kind].([]object)
		userNamed := false
		for _, m := range explicit {
			if m[1] != spec.label {
				continue
			}
			userNamed = true
			if len(rows) >= 200 || len(explicit) > 1 && strings.Count(turn.text, spec.label) > 1 {
				continue
			}
			name := m[2] + m[3]
			var matches []object
			for _, r := range rows {
				if r["name"] == name || r["slug"] == name {
					matches = append(matches, r)
				}
			}
			if len(matches) == 1 && args[spec.field] == nil && !strings.ContainsAny(turn.text, "不禁别勿") {
				args[spec.field] = matches[0]["id"]
			}
		}
		auto := false
		if !userNamed && simple && args[spec.field] == nil && len(rows) == 1 && !noDraftDefault.MatchString(turn.text) {
			args[spec.field] = rows[0]["id"]
			auto = true
		}
		if args[spec.field] != nil {
			for _, r := range rows {
				if r["id"] == args[spec.field] {
					prefix := "项目已核实"
					if auto {
						prefix = "唯一可见候选，采用前确认"
					}
					labels = append(labels, spec.label+" · "+field(r, "name")+"（"+prefix+"）")
				}
			}
		} else if userNamed || simple && len(rows) > 1 {
			names := []string{}
			for _, r := range rows[:min(len(rows), 6)] {
				names = append(names, field(r, "name"))
			}
			msg := "请确认" + spec.label
			if len(names) > 0 {
				msg += "，可选 " + strings.Join(names, "、")
			}
			pending = append(pending, msg)
		}
	}
	// Only infer the direction from an explicit history or build-only request.
	// Named definitions never imply a particular immutable version.
	history := args["templateId"] == "HISTORY_DEPLOY" || requiresHistoryInput(turn.text) || strings.Contains(turn.text, "回滚")
	buildOnly := args["templateId"] == "BUILD_ONLY" || draftOnlyBuild.MatchString(turn.text)
	if history != buildOnly && action == "list_project_resources" && args["artifactIds"] == nil && args["artifactInputs"] == nil && args["newArtifacts"] == nil && !strings.ContainsAny(turn.text, "不禁别勿") && !strings.Contains(turn.text, "上游") && !draftNamedVersion.MatchString(turn.text) {
		rows, _ := choices["artifacts"].([]object)
		var ids []string
		for _, m := range explicit {
			if m[1] != "产物" {
				continue
			}
			name := m[2] + m[3]
			var matches []string
			for _, row := range rows {
				if row["name"] == name || row["slug"] == name {
					matches = append(matches, field(row, "id"))
				}
			}
			if len(matches) != 1 || len(rows) >= 200 {
				pending = append(pending, "请核对指定产物的名称和项目归属")
				continue
			}
			if !slices.Contains(ids, matches[0]) {
				ids = append(ids, matches[0])
				labels = append(labels, "产物 · "+name+"（项目已核实）")
			}
		}
		if len(ids) > 0 {
			if history {
				inputs := []any{}
				for _, id := range ids {
					inputs = append(inputs, object{"artifactDefinitionId": id, "source": "RUN_PARAMETER"})
				}
				args["artifactInputs"] = inputs
				pending = append(pending, "运行时选择历史版本")
			} else {
				outputs := []any{}
				for _, id := range ids {
					outputs = append(outputs, id)
				}
				args["artifactIds"] = outputs
			}
		}
	}
	if len(labels) > 0 {
		advice["bindings"] = labels
	}
	if len(pending) > 0 {
		advice["pending"] = pending
	}
	return nil
}

func (turn *chatTurn) templateChoices(q *request, project string, scopes map[string]proposalScope) ([]object, error) {
	if turn.page["repositoryId"] != nil || turn.page["serviceId"] != nil || q.user.Role != "ADMIN" && q.user.Role != "OPERATOR" {
		return nil, nil
	}
	for _, key := range []string{"", project} {
		g := scopes[key]
		if g.RepositoryIDs != nil || g.ServerIDs != nil || len(g.ActionRules) > 0 || g.AllowedActions != nil && !slices.Contains(g.AllowedActions, draftGraphTool) {
			return nil, nil
		}
	}
	for _, action := range []string{"list_execution_flows", "get_project", "list_project_resources", draftGraphTool} {
		if checkToolScope(scopes, action, project, nil, nil) != nil {
			return nil, nil
		}
	}
	var exists bool
	if err := q.row("select exists(select 1 from execution_graphs where project_id=?)", project).Scan(&exists); err != nil || !exists {
		return nil, err
	}
	summaries, err := q.customTemplateSummaries(project)
	return summaries[:min(len(summaries), 20)], err
}
