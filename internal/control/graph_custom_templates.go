package control

import (
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// A template is a project setting, never a live flow. Save the canvas, not a
// client-provided compiled projection, and never keep a copy of a rule secret.
func (a *API) customTemplateRoutes(r chi.Router) {
	const base = graphPrefix + "/custom-templates"
	a.direct(r, "GET", base, 200, operator, readSnapshot(operator, func(q *request) (any, error) {
		if _, err := q.graphRow(); err != nil {
			return nil, err
		}
		return q.customTemplateSummaries(q.templateSource())
	}))
	a.direct(r, "GET", base+"/{template}", 200, operator, readSnapshot(operator, func(q *request) (any, error) {
		if _, err := q.graphRow(); err != nil {
			return nil, err
		}
		return q.customTemplate(q.graphProject())
	}))
	a.route(r, "PUT", base+"/{template}", 200, operator, (*request).saveCustomTemplate)
	a.route(r, "DELETE", base+"/{template}", 200, operator, (*request).deleteCustomTemplate)
	a.direct(r, "POST", base+"/{template}/preview", 200, operator, readSnapshot(operator, func(q *request) (any, error) { return q.useCustomTemplate(false) }))
	a.route(r, "POST", base+"/{template}/apply", 201, operator, func(q *request) (any, error) { return q.useCustomTemplate(true) })
}

func (q *request) templateSource() string {
	if source := q.URL.Query().Get("sourceProjectId"); source != "" {
		return source
	}
	return q.graphProject()
}

func templateKey(project, id string) string { return "graph-template:" + project + ":" + id }

func (q *request) customTemplateSummaries(project string) ([]object, error) {
	if q.user.Role != "OPERATOR" && q.user.Role != "ADMIN" {
		return []object{}, nil
	}
	if _, err := q.graphRowFor(project); err != nil {
		return nil, err
	}
	rows, err := q.rows("select value_json from system_settings where key like ? order by updated_at desc,key", templateKey(project, "%"))
	if err != nil {
		return nil, err
	}
	summaries := make([]object, 0, len(rows))
	for _, r := range rows {
		t, err := parseObject(r["value_json"])
		if err != nil {
			return nil, err
		}
		view := selectFields(t, "id", "revision", "name", "description")
		view["entryCount"] = len(items(at(t, "canvas", "endpoints")))
		// Publish only parameter and trigger types/counts. Descriptions are
		// untrusted display text and do not grant permission to use resources.
		parameterCounts, triggerCounts := map[string]int{}, map[string]int{}
		binder := templateBinder{seen: map[[2]string]object{}}
		binder.remap(obj(t["canvas"]), items(t["triggers"]), uuid.Nil)
		for _, p := range binder.parameters {
			parameterCounts[field(p, "kind")]++
		}
		for _, r := range items(t["triggers"]) {
			triggerCounts[field(obj(r), "kind")]++
		}
		view["parameterCounts"], view["triggerCounts"] = parameterCounts, triggerCounts
		summaries = append(summaries, view)
	}
	return summaries, nil
}

func (q *request) customTemplate(project string) (object, error) {
	id := chi.URLParam(q.Request, "template")
	if !catalogRunID.MatchString(id) {
		return nil, reject(400, "模板 ID 无效")
	}
	if _, err := q.graphRowFor(project); err != nil {
		return nil, err
	}
	var raw string
	err := q.row("select value_json from system_settings where key=?", templateKey(project, id)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "当前项目中没有此模板")
	}
	if err != nil {
		return nil, err
	}
	return parseObject(raw)
}

// Do not allow a pasted API callback, embedded credentials or private key to
// become part of a reusable command, label or unstructured description.
var unsafeTemplateText = regexp.MustCompile("(?i)(/graph-webhooks/|-----BEGIN [A-Z ]*PRIVATE KEY-----|[a-z]+://[^/[:space:]]+@|bearer[[:space:]]+[a-z0-9._~-]+|(?:token|password|secret|api[_-]?key)[[:space:]]*[:=][[:space:]]*[^[:space:]]+)")

func checkTemplateText(v any) error {
	switch raw := v.(type) {
	case string:
		if unsafeTemplateText.MatchString(raw) || redactLogText(raw, nil) != raw || strings.ContainsRune(raw, 0) {
			return reject(400, "模板内容含敏感值或回调地址，请改用凭据引用")
		}
	case object:
		for _, x := range raw {
			if err := checkTemplateText(x); err != nil {
				return err
			}
		}
	case []any:
		for _, x := range raw {
			if err := checkTemplateText(x); err != nil {
				return err
			}
		}
	}
	return nil
}

// Inline variables are always unbound. A missing value means the user must
// choose a new credential. An empty value denotes a plain runtime parameter.
func (q *request) portableCanvas(raw any) (object, object, error) {
	canvas, err := graphdraft.DraftFields(object{"canvas": raw})
	if err != nil {
		return nil, nil, graphIssue(err)
	}
	if len(items(canvas["endpoints"])) == 0 || len(items(canvas["templates"])) > 0 {
		return nil, nil, reject(400, "请选择至少一个完整入口，仅保留本次模板需要的节点")
	}
	if issues := q.stepIssues(canvas, false); len(issues) > 0 {
		return nil, nil, graphCandidateRejected(issues[0])
	}
	compiled, err := graphdraft.Compile(canvas, true)
	if err != nil {
		return nil, nil, graphIssue(err)
	}
	included := map[string]bool{}
	for _, flow := range items(compiled["flows"]) {
		for _, node := range items(at(flow, "nodes")) {
			included[field(obj(node), "id")] = true
		}
	}
	if len(included) != len(items(canvas["nodes"])) {
		return nil, nil, reject(400, "模板中存在未连接到入口的节点，请先完成连线或移除未使用节点")
	}
	kinds := object{}
	for _, v := range items(canvas["nodes"]) {
		node := obj(v)
		start, finish := obj(node["start"]), obj(node["finish"])
		if node["flowId"] != nil || start["release"] != nil && !known(obj(start["release"]), "serviceId") || finish != nil && !known(finish, "workspaceRetention", "artifacts") {
			return nil, nil, reject(400, "请先将旧流调用或历史交付配置改为显式产物输入和登记")
		}
		for _, key := range []string{"environmentEntries", "variables"} {
			for _, entry := range items(start[key]) {
				variable := obj(entry)
				if key == "variables" || variable["kind"] == "VARIABLE" {
					if variable["value"] != nil && variable["credentialId"] == nil {
						variable["value"] = ""
					} else {
						delete(variable, "value")
					}
					delete(variable, "credentialId")
				}
			}
		}
		for _, scope := range []object{start, finish} {
			for _, a := range items(scope["artifacts"]) {
				kinds[field(obj(a), "artifactDefinitionId")] = nil
			}
		}
	}
	if len(kinds) > 0 {
		rows, err := q.rows("select id,kind,slug from project_artifact_definitions where project_id=?", q.graphProject())
		if err != nil {
			return nil, nil, err
		}
		aliases := map[string]string{}
		for _, row := range rows {
			if _, used := kinds[field(row, "id")]; used {
				kinds[field(row, "id")] = row["kind"]
				aliases[field(row, "id")] = artifactEnvKey(field(row, "slug"))
			}
		}
		// Preserve the original command variable when the destination uses
		// a different slug. The graph runner supports this explicit alias.
		for _, node := range items(canvas["nodes"]) {
			for _, v := range items(at(node, "start", "artifacts")) {
				input := obj(v)
				alias := aliases[field(input, "artifactDefinitionId")]
				if input["key"] == nil && graphInputKey.MatchString(alias) {
					input["key"] = alias
				}
			}
		}
		for _, kind := range kinds {
			if kind == nil {
				return nil, nil, reject(400, "模板中有不属于当前项目的产物，请重新选择产物定义")
			}
		}
	}
	return canvas, kinds, nil
}

func portableTriggers(canvas object, raw any) ([]any, error) {
	rules, ok := raw.([]any)
	if !ok || len(rules) > 100 {
		return nil, reject(400, "触发规则列表无效或超过 100 项")
	}
	starts := items(canvas["endpoints"])
	dependencies := map[string][]string{}
	for i, v := range rules {
		r := obj(v)
		flow := field(r, "flowId")
		if !validText(field(r, "name"), 1, 100) || findObject(starts, "startId", flow) == nil || !slices.Contains([]string{"UPSTREAM", "WEBHOOK", "CRON", "API"}, field(r, "kind")) {
			return nil, reject(400, "触发规则名称、类型或所属入口无效")
		}
		if len(obj(r["parameterMappings"])) > 0 || r["inputValue"] != nil {
			return nil, reject(400, "模板不能复制触发参数值或映射，请移除该规则并在采用后重新配置")
		}
		rule := selectFields(r, "name", "kind", "flowId", "upstreamFlowId", "upstreamStatus", "sourceId", "repositoryId", "ref", "refPrefix", "tagPattern", "pushFilter", "cron", "timeZone", "cronMode", "buildOnFirstObservation", "webhookProtocol")
		for key, value := range rule {
			if value == nil {
				delete(rule, key)
				continue
			}
			if key == "buildOnFirstObservation" {
				if _, ok := value.(bool); !ok {
					return nil, reject(400, "首次轮询开关无效")
				}
			} else if !validTriggerText(value, 512) {
				return nil, reject(400, "触发器字段无效")
			}
		}
		if rule["kind"] == "UPSTREAM" {
			up := field(rule, "upstreamFlowId")
			if !flowPath.MatchString(up) || !slices.Contains([]string{"SUCCESS", "FAILED", "ANY"}, field(rule, "upstreamStatus")) {
				return nil, reject(400, "请选择上游入口和完成状态")
			}
			dependencies[flow] = append(dependencies[flow], up)
		} else if rule["upstreamFlowId"] != nil || rule["upstreamStatus"] != nil {
			return nil, reject(400, "仅上游触发可设置入口依赖")
		}
		rule["enabled"] = false
		rules[i] = rule
	}
	state := map[string]int{}
	var cyclic func(string) bool
	cyclic = func(id string) bool {
		if state[id] != 0 {
			return state[id] == 1
		}
		state[id] = 1
		if slices.ContainsFunc(dependencies[id], cyclic) {
			return true
		}
		state[id] = 2
		return false
	}
	for _, pair := range starts {
		id := field(obj(pair), "startId")
		if cyclic(id) {
			return nil, reject(400, "模板中的上游依赖形成循环")
		}
		for _, a := range items(at(findObject(items(canvas["nodes"]), "id", id), "start", "artifacts")) {
			if at(a, "source") == "UPSTREAM" && len(dependencies[id]) == 0 {
				return nil, reject(400, "上游产物输入必须关联触发依赖，可选择待绑定上游")
			}
		}
	}
	return rules, nil
}

func (q *request) saveCustomTemplate() (any, error) {
	body, err := q.body("name", "description", "expectedRevision", "canvas", "triggers")
	if err != nil {
		return nil, err
	}
	id, project := chi.URLParam(q.Request, "template"), q.graphProject()
	name := strings.TrimSpace(field(body, "name"))
	if !catalogRunID.MatchString(id) || !validText(name, 1, 100) || !validTriggerText(body["description"], 500) {
		return nil, reject(400, "请填写模板名称（1 至 100 字）及说明（至多 500 字）")
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	if _, err = q.graphRow(); err != nil {
		return nil, err
	}
	canvas, kinds, err := q.portableCanvas(body["canvas"])
	if err != nil {
		return nil, err
	}
	if body["triggers"] == nil {
		body["triggers"] = []any{}
	}
	triggers, err := portableTriggers(canvas, body["triggers"])
	if err != nil {
		return nil, err
	}
	t := object{"id": id, "name": name, "description": body["description"], "canvas": canvas, "triggers": triggers, "artifactKinds": kinds}
	roots, err := q.templateCheckoutRoots(project, canvas)
	if err != nil {
		return nil, err
	}
	if len(roots) > 0 {
		t["checkoutRoots"] = roots
	}
	if err = checkTemplateText(t); err != nil {
		return nil, err
	}
	t["revision"] = selectionHash([]any{t, body["expectedRevision"]})
	key := templateKey(project, id)
	old, err := q.customTemplate(project)
	if err != nil {
		var p *problem
		if !errors.As(err, &p) || p.status != 404 {
			return nil, err
		}
		if body["expectedRevision"] != nil {
			return nil, reject(409, "模板已删除，请刷新后重试")
		}
		_, err = q.exec("insert into system_settings(key,value_json,updated_at) values(?,?,?)", key, encode(t), now())
	} else {
		if old["revision"] == t["revision"] {
			return old, nil
		}
		if old["revision"] != body["expectedRevision"] {
			return nil, reject(409, "模板已被其他操作更新，请刷新后核对修改")
		}
		_, err = q.exec("update system_settings set value_json=?,updated_at=? where key=?", encode(t), now(), key)
	}
	if err != nil {
		return nil, err
	}
	return t, q.audit("execution_graph.template_save", "graph_template", id, object{"projectId": project, "revision": t["revision"]})
}

func (q *request) deleteCustomTemplate() (any, error) {
	if err := q.graphLock(); err != nil {
		return nil, err
	}
	t, err := q.customTemplate(q.graphProject())
	if err != nil {
		return nil, err
	}
	if t["revision"] != q.URL.Query().Get("expectedRevision") {
		return nil, reject(409, "模板已变更，请刷新后再删除")
	}
	if _, err = q.exec("delete from system_settings where key=?", templateKey(q.graphProject(), field(t, "id"))); err != nil {
		return nil, err
	}
	return success(), q.audit("execution_graph.template_delete", "graph_template", t["id"], object{"projectId": q.graphProject()})
}
