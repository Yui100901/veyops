package control

import (
	"slices"

	"github.com/Yui100901/veyops/internal/graphdraft"
)

// triggerType and triggerRule are internal values from an authenticated rule,
// never body parameters. Manual includes the console, API clients submitting
// a form, retries, scoped workspaces, release actions and AI delegation.
func entryPermitted(in graphStart, flow object) error {
	kind := in.triggerType
	if kind == "" {
		kind = "MANUAL"
	} else if kind == "MANUAL" {
		return reject(403, "启动来源缺少有效规则")
	}
	if slices.Contains(graphdraft.EntrySources(flow), kind) {
		return nil
	}
	if kind == "MANUAL" {
		return reject(403, "此入口已禁止手动启动，可查看历史或使用无副作用模拟")
	}
	return reject(403, "此入口不允许当前触发来源，请检查开始节点的启动设置")
}

// Historical publications retain their restrictions. A link to a formerly
// open version cannot be used to bypass a newer manual-start restriction.
func (q *request) checkEntry(in graphStart, flow, graph object) error {
	if err := entryPermitted(in, flow); err != nil {
		return err
	}
	current, _ := graph["publishedVersion"].(int64)
	if current == 0 || in.version == current || in.triggerType != "" {
		return nil
	}
	var raw string
	if e := q.row("select definition_json from execution_graph_versions where graph_id=? and version=? and operation_plan_version_id is null", graph["id"], current).Scan(&raw); e != nil {
		return e
	}
	live, e := unmarshalGraph(raw)
	if e != nil {
		return e
	}
	if entry := findObject(items(live["flows"]), "id", in.flowID); entry != nil {
		return entryPermitted(in, entry)
	}
	return nil
}

// Only newly instantiated templates with exclusively linked inputs get this
// default. Never infer permissions for existing versions, mixed rules or a
// template that explicitly listed (or disabled) sources.
func defaultLinkedSources(canvas object, rules []object) {
	byFlow := map[string][]any{}
	mixed := map[string]bool{}
	for _, r := range rules {
		id, kind := field(r, "flowId"), field(r, "kind")
		if kind != "UPSTREAM" && kind != "RESOURCE_EVENT" && kind != "FLOW_CALL" {
			mixed[id] = true
			continue
		}
		if !slices.Contains(byFlow[id], any(kind)) {
			byFlow[id] = append(byFlow[id], kind)
		}
	}
	for _, v := range items(canvas["nodes"]) {
		node := obj(v)
		id := field(node, "id")
		if node["type"] != "START" || mixed[id] || len(byFlow[id]) == 0 {
			continue
		}
		start := obj(node["start"])
		if _, ok := start["allowedSources"]; ok {
			continue
		}
		if start == nil {
			start = object{}
			node["start"] = start
		}
		start["allowedSources"] = byFlow[id]
	}
}
