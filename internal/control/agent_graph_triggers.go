package control

import (
	"errors"
	"slices"
	"strings"
)

func draftSourceRule(rule object) bool {
	return rule["kind"] == "WEBHOOK" || rule["kind"] == "CRON" && rule["cronMode"] == "POLL"
}

// No model-supplied rule IDs, versions, credentials, mappings, enable flags or
// destinations. The destination always belongs to this newly generated graph.
func draftRuleFields(raw object, start string, sources []object) (object, error) {
	invalid := draftInputHint("triggers 只接受暂停的新规则，需要 name 和合法的 kind。请勿提交凭据、enabled、版本、flowId 或其他未声明的字段。")
	if !draftName(raw) {
		return nil, invalid
	}
	keys := []string{"name", "kind"}
	switch raw["kind"] {
	case "API":
	case "UPSTREAM":
		keys = append(keys, "upstreamFlowId", "upstreamStatus")
	case "CRON":
		keys = append(keys, "cron", "timeZone", "cronMode")
		if raw["cronMode"] == "POLL" {
			keys = append(keys, "buildOnFirstObservation")
			if raw["buildOnFirstObservation"] != nil {
				if _, ok := raw["buildOnFirstObservation"].(bool); !ok {
					return nil, invalid
				}
			}
		}
	case "WEBHOOK":
		keys = append(keys, "webhookProtocol", "tagPattern")
		if raw["tagPattern"] != nil && (len(sources) == 0 || raw["ref"] != nil || !validTagPattern(field(raw, "tagPattern"))) {
			return nil, draftInputHint("Git 标签触发需要仓库。请填写 tagPattern 为 *、标签前缀后加 * 或 SEMVER，省略触发规则的 ref。")
		}
	default:
		return nil, invalid
	}
	if draftSourceRule(raw) {
		keys = append(keys, "repositoryId", "ref")
	}
	if !known(raw, keys...) {
		return nil, invalid
	}
	for k, v := range raw {
		if k != "buildOnFirstObservation" {
			if _, ok := v.(string); !ok {
				return nil, invalid
			}
		}
	}
	b := selectFields(raw, keys...)
	b["enabled"] = false
	b["flowId"] = start
	if draftSourceRule(raw) && len(sources) == 0 && (raw["repositoryId"] != nil || raw["ref"] != nil || raw["cronMode"] == "POLL" || raw["webhookProtocol"] == "GITEA" || raw["webhookProtocol"] == "BEARER") {
		return nil, draftInputHint("源码触发必须先在入口选择仓库。无仓库时不能轮询或关联 Git 推送。")
	}
	if draftSourceRule(raw) && len(sources) > 0 {
		id := field(raw, "repositoryId")
		if id == "" && len(sources) == 1 {
			id = field(sources[0], "repositoryId")
		}
		found := false
		for _, s := range sources {
			if s["repositoryId"] == id {
				b["repositoryId"], b["sourceId"] = id, s["id"]
				found = true
				if r := obj(s["ref"]); r["kind"] == "BRANCH" && b["ref"] == nil && b["tagPattern"] == nil {
					b["ref"] = "refs/heads/" + field(r, "value")
				}
			}
		}
		if !found {
			return nil, draftInputHint("请把推送或轮询的 repositoryId 设为当前入口选中的一个仓库。")
		}
	}
	if ref := field(b, "ref"); ref != "" && !strings.HasPrefix(ref, "refs/") {
		b["ref"] = "refs/heads/" + ref
	}
	b["name"] = strings.TrimSpace(field(b, "name"))
	return b, nil
}

func (q *request) previewDraftRules(project string, rules []object, compiled object) error {
	if len(rules) == 0 {
		return nil
	}
	if q.user.Role != "ADMIN" {
		return draftInputHint("仅管理员可随草稿创建触发规则，请省略 triggers 和 downstream 并说明缺项。")
	}
	def := compiled
	seen := map[string]bool{}
	for _, rule := range rules {
		// Resolve native schedules, source bindings and upstream references, but
		// never ask to run a preflight, generate secrets or perform network I/O.
		r, _, err := q.configureGraphRule(rule, object{}, def, project, "", false, now())
		if err != nil {
			var p *problem
			if errors.As(err, &p) && p.status < 500 {
				return draftInputHint("触发器预检未通过。定时须用五段 cron 和有效时区，推送与轮询须绑定当前仓库的有效分支，上游须为不同的真实入口。")
			}
			return err
		}
		if r.kind == "UPSTREAM" && findObject(items(def["flows"]), "id", field(r.cfg, "upstreamFlowId")) == nil {
			stored, err := q.triggerDefinition(project, 0, true)
			if err != nil {
				return err
			}
			def = object{"canvas": compiled["canvas"], "flows": append(slices.Clone(items(compiled["flows"])), items(stored["flows"])...)}
		}
		if err = q.checkDraftDependency(r, def); err != nil {
			return err
		}
		key := selectionHash([]any{r.flow, r.kind, selectFields(r.cfg, "cron", "timeZone", "cronMode", "upstreamFlowId", "upstreamStatus", "sourceId", "webhookProtocol", "ref", "tagPattern")})
		if seen[key] {
			return draftInputHint("同一入口的相同触发规则只添加一次。")
		}
		seen[key] = true
		// Show the effective defaults before the human decides to adopt.
		for _, k := range []string{"timeZone", "cronMode", "upstreamStatus", "webhookProtocol", "buildOnFirstObservation"} {
			if r.cfg[k] != nil {
				rule[k] = r.cfg[k]
			}
		}
	}
	return nil
}

func (q *request) checkDraftDependency(r *graphRule, def object) error {
	flow, err := triggerFlow(def, r.flow)
	if err != nil {
		return err
	}
	start := findObject(items(flow["nodes"]), "type", "START")
	var outputs []any
	if r.kind == "UPSTREAM" {
		if err = q.checkUpstream(r, def); err != nil {
			return err
		}
		up, err := triggerFlow(def, field(r.cfg, "upstreamFlowId"))
		if err != nil {
			return err
		}
		outputs = items(at(findObject(items(up["nodes"]), "type", "END"), "finish", "artifacts"))
	}
	for _, v := range items(at(start, "start", "artifacts")) {
		switch at(v, "source") {
		case "UPSTREAM":
			if r.kind != "UPSTREAM" || r.cfg["upstreamStatus"] != "SUCCESS" || findObject(outputs, "artifactDefinitionId", field(obj(v), "artifactDefinitionId")) == nil {
				return draftInputHint("上游引用需要 SUCCESS 规则，并由该上游登记全部对应产物。请核对 list_execution_flows 返回的产物，缺少上游时保留 UPSTREAM 输入并说明尚不能绑定。")
			}
		case "RUN_PARAMETER":
			return draftInputHint("无人值守的规则不能替用户选择历史版本。请改为手动选择，或在明确版本后使用 FIXED。")
		}
	}
	return nil
}

func (q *request) saveDraftRules(raw []any, revision int64, fragment object) ([]object, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if q.user.Role != "ADMIN" {
		return nil, reject(403, "只有管理员可以保存触发规则")
	}
	g, err := q.graphRow()
	if err != nil {
		return nil, err
	}
	def, err := unmarshalGraph(field(g, "draft_json"))
	if err != nil {
		return nil, err
	}
	stamp := now()
	var saved []object
	for _, v := range raw {
		b := obj(v)
		if b["enabled"] != false || b["credentialId"] != nil || findObject(items(fragment["endpoints"]), "startId", field(b, "flowId")) == nil {
			return nil, reject(400, "只能为本次新增入口保存暂停的触发规则")
		}
		b["draftRevision"] = float64(revision)
		r, _, err := q.configureGraphRule(b, g, nil, q.graphProject(), "", false, stamp)
		if err != nil {
			return nil, err
		}
		if err = q.checkDraftDependency(r, def); err != nil {
			return nil, reject(409, "请核对当前上游及其登记产物后重新生成规则")
		}
		rule, err := q.persistGraphRule(r, stamp, false)
		if err != nil {
			return nil, err
		}
		saved = append(saved, selectFields(rule, "id", "kind", "name", "enabled", "flowId"))
	}
	return saved, nil
}

// The strict FROM_UPSTREAM template always needs a rule. A native draft
// can keep an unresolved UPSTREAM input without inventing a producer.
func (turn *chatTurn) missingProducerHint(reason draftInputHint) error {
	if chosenBuiltin.MatchString(turn.text) {
		return reason + "请在画布中先建立或选择能提供所有输入的上游入口，保留模板和成功触发要求，不能自动切换为历史版本。"
	}
	return reason + "若用户指定了模板，请先确认上游。否则可同时省略 templateId 和未绑定的上游规则，保留 artifactInputs 中的 UPSTREAM 引用，明确提示待绑定，不要改成历史版本。"
}

// Only resolve a missing ID for an explicitly requested UPSTREAM rule.
// Never guess between producers, use hidden flows or pick a published
// version that is no longer in the draft being edited.
func (turn *chatTurn) inferDraftProducer(q *request, args object, scopes map[string]proposalScope) error {
	rules := items(args["triggers"])
	if len(rules) > 8 || len(items(args["artifactInputs"])) > 20 {
		return nil
	}
	for _, raw := range rules {
		rule := obj(raw)
		if rule["kind"] != "UPSTREAM" || rule["upstreamFlowId"] != nil {
			continue
		}
		project := field(args, "projectId")
		if q.user.Role != "ADMIN" || turn.project != "" && turn.project != project || turn.page["repositoryId"] != nil {
			return reject(403, "无法在当前范围查找上游")
		}
		for _, tool := range []string{draftGraphTool, "get_project", "list_execution_flows", "list_project_resources"} {
			if err := checkToolScope(scopes, tool, project, nil, nil); err != nil {
				return err
			}
		}
		if err := q.project(project); err != nil {
			return err
		}
		needs := []string{}
		for _, v := range items(args["artifactInputs"]) {
			if at(v, "source") == "UPSTREAM" {
				needs = append(needs, field(obj(v), "artifactDefinitionId"))
			}
		}
		if len(needs) == 0 {
			return draftInputHint("未指定上游时需要先声明来自同一上游的 artifactInputs，或查询草稿并明确给出 upstreamFlowId。")
		}
		def, err := q.triggerDefinition(project, 0, true)
		if err != nil {
			return err
		}
		match := ""
		for _, v := range items(def["flows"]) {
			flow := obj(v)
			if flow["model"] != "FLOW_V2" || !visibleAgentFlow(flow, turn.page) {
				continue
			}
			end := findObject(items(flow["nodes"]), "type", "END")
			outputs := items(at(end, "finish", "artifacts"))
			if slices.ContainsFunc(needs, func(id string) bool { return id == "" || findObject(outputs, "artifactDefinitionId", id) == nil }) {
				continue
			}
			if match != "" {
				return turn.missingProducerHint("存在多个匹配的上游，请从 list_execution_flows(draft=true) 确认 upstreamFlowId。")
			}
			match = field(flow, "id")
		}
		if match == "" {
			return turn.missingProducerHint("草稿中没有能提供全部所选产物的上游。")
		}
		rule["upstreamFlowId"] = match
	}
	return nil
}
