package control

import (
	"slices"
	"strings"
)

// Only authored resource fields participate. Shell scripts, free text and the
// repository provenance of a deploy-only snapshot do not keep a resource live.
type projectResource struct{ kind, id, clone string }

func obj(v any) object { m, _ := v.(map[string]any); return m }
func at(v any, keys ...string) any {
	for _, key := range keys {
		v = obj(v)[key]
	}
	return v
}
func items(v any) []any { a, _ := v.([]any); return a }
func firstValue(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}
func (r projectResource) matches(kind string, v any) bool {
	if kind != r.kind {
		return false
	}
	if a, ok := v.([]any); ok {
		return slices.ContainsFunc(a, func(x any) bool { return r.matches(kind, x) })
	}
	if o := obj(v); o != nil {
		v = firstValue(o["id"], o["serviceId"], o["artifactId"])
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return false
	}
	if s == r.id {
		return true
	}
	if kind == "REPOSITORY" && r.clone != "" {
		u, e := repoURL(s)
		return e == nil && u == r.clone
	}
	return false
}
func (r projectResource) bound(kind string, b any) bool {
	switch at(b, "kind") {
	case "VALUE":
		return r.matches(kind, at(b, "value"))
	case "FIRST_AVAILABLE":
		for _, v := range items(at(b, "sources")) {
			if r.bound(kind, v) {
				return true
			}
		}
	}
	return false
}
func findObject(list []any, key string, value any) object {
	for _, v := range list {
		if at(v, key) == value {
			return obj(v)
		}
	}
	return nil
}
func startInputs(flow object) []any {
	return items(findObject(items(flow["nodes"]), "type", "START")["inputs"])
}
func (r projectResource) flow(flow object, flows map[string]object) bool {
	simple := flow["model"] == "FLOW_V2"
	grouped := at(flow, "compiled", "presetResourceGroups") == true
	if !simple && !grouped && r.matches("SERVICE", flow["serviceId"]) {
		return true
	}
	for _, v := range items(flow["nodes"]) {
		n := obj(v)
		id := field(n, "id")
		if simple {
			if r.matches("SERVICE", at(n, "start", "release", "serviceId")) {
				return true
			}
			for _, s := range items(at(n, "start", "sources")) {
				if r.matches("REPOSITORY", at(s, "repositoryId")) {
					return true
				}
				for _, m := range items(at(s, "submodules")) {
					if r.matches("REPOSITORY", at(m, "repositoryId")) {
						return true
					}
				}
			}
			continue
		}
		checkout := firstValue(at(n, "checkout", "repositoryId"), at(n, "build", "repositoryId"), at(n, "delivery", "build", "repositoryId"))
		if r.matches("REPOSITORY", checkout) || at(n, "deploy", "composeSource", "kind") == "REPOSITORY_FILE" && r.matches("REPOSITORY", at(n, "deploy", "composeSource", "repositoryId")) || r.matches("SERVICE", at(n, "delivery", "serviceId")) {
			return true
		}
		for _, fields := range [][]any{items(n["inputs"]), items(at(n, "shell", "params"))} {
			for _, f := range fields {
				if r.matches(field(obj(f), "type"), at(f, "defaultValue")) {
					return true
				}
			}
		}
		ports := map[string]string{}
		typ := field(n, "type")
		declared := n["declaredPorts"] == true
		if typ == "FUNCTION" {
			typ = field(n, "operation")
			declared = true
		}
		switch typ {
		case "CHECKOUT":
			ports["repository"] = "REPOSITORY"
		case "BUILD":
			ports["repository"] = "REPOSITORY"
			ports["service"] = "SERVICE"
		case "DEPLOY_ARTIFACT", "ROLLBACK_ARTIFACT", "REGISTER_ARTIFACT":
			ports["service"] = "SERVICE"
		case "CHECK", "SHELL":
			ports["service"] = "SERVICE"
			fields := items(at(n, "shell", "params"))
			if declared && n["inputs"] != nil {
				fields = items(n["inputs"])
			}
			for _, f := range fields {
				k := field(obj(f), "id")
				if k != "service" {
					ports[k] = field(obj(f), "type")
				}
			}
		case "FLOW_CALL":
			for _, f := range startInputs(flows[field(n, "flowId")]) {
				ports[field(obj(f), "id")] = field(obj(f), "type")
			}
		}
		bindings := at(flow, "inputBindings", id)
		if grouped {
			bindings = at(flow, "compiled", "nodes", id, "inputBindings")
		}
		for k, kind := range ports {
			if r.matches(kind, at(n, "inputDefaults", k)) || r.bound(kind, at(bindings, k)) {
				return true
			}
		}
		if typ == "END" {
			for _, f := range items(n["outputs"]) {
				if r.bound(field(obj(f), "type"), at(flow, "outputBindings", field(obj(f), "id"))) {
					return true
				}
			}
		}
	}
	return false
}
func graphFlows(def object) map[string]object {
	m := map[string]object{}
	for _, f := range items(def["flows"]) {
		m[field(obj(f), "id")] = obj(f)
	}
	return m
}
func (r projectResource) called(start string, flows map[string]object) bool {
	seen := map[string]bool{}
	pending := []string{start}
	for len(pending) > 0 {
		key := pending[0]
		pending = pending[1:]
		if seen[key] {
			continue
		}
		seen[key] = true
		f := flows[key]
		if r.flow(f, flows) {
			return true
		}
		for _, n := range items(f["nodes"]) {
			if at(n, "type") == "FLOW_CALL" {
				pending = append(pending, field(obj(n), "flowId"))
			}
		}
	}
	return false
}
func (r projectResource) trigger(flow string, flows map[string]object, config object) bool {
	if r.matches("REPOSITORY", config["repositoryId"]) || r.called(flow, flows) {
		return true
	}
	for _, f := range startInputs(flows[flow]) {
		v := at(config, "parameterMappings", field(obj(f), "id"))
		if at(v, "source") == "VALUE" && r.matches(field(obj(f), "type"), at(v, "value")) {
			return true
		}
	}
	return false
}
func (r projectResource) plan(p object, deploy bool) bool {
	if r.matches("SERVICE", p["serviceId"]) || r.matches("REPOSITORY", at(p, "environmentFile", "repositoryId")) || r.matches("REPOSITORY", at(p, "profile", "delivery", "composeSource", "repositoryId")) {
		return true
	}
	if !deploy && p["type"] != "DEPLOY_ARTIFACT" && p["type"] != "ROLLBACK_ARTIFACT" && len(items(p["artifactIds"])) == 0 {
		if r.matches("REPOSITORY", firstValue(at(p, "source", "repositoryId"), at(p, "profile", "definition", "repositoryId"))) {
			return true
		}
		for _, v := range items(p["sourceSnapshot"]) {
			if r.matches("REPOSITORY", at(v, "repositoryId")) {
				return true
			}
		}
	}
	for _, v := range items(p["alternatives"]) {
		if r.plan(obj(v), deploy) {
			return true
		}
	}
	return false
}
func (r projectResource) run(p object, flowID string, flows map[string]object) bool {
	simple := obj(p["simplified"])
	if r.matches("SERVICE", simple["serviceId"]) || r.matches("REPOSITORY", at(simple, "dotenv", "repositoryId")) {
		return true
	}
	for _, v := range items(simple["sources"]) {
		if r.matches("REPOSITORY", at(v, "source", "repositoryId")) {
			return true
		}
		for _, m := range items(at(v, "source", "submodules")) {
			if r.matches("REPOSITORY", at(m, "repositoryId")) {
				return true
			}
		}
	}
	for _, v := range items(simple["environmentEntries"]) {
		if at(v, "kind") == "FILE" && r.matches("REPOSITORY", at(v, "repositoryId")) {
			return true
		}
	}
	f := flows[flowID]
	for _, fieldDef := range startInputs(f) {
		if r.matches(field(obj(fieldDef), "type"), at(p, "inputs", "parameters", field(obj(fieldDef), "id"))) {
			return true
		}
	}
	nodes := items(f["nodes"])
	for k, v := range obj(firstValue(p["plans"], p["deliveries"])) {
		key := k[strings.LastIndex(k, ":")+1:]
		node := findObject(nodes, "id", key)
		if r.plan(obj(v), node["type"] == "DEPLOY_ARTIFACT" || node["type"] == "ROLLBACK_ARTIFACT") {
			return true
		}
	}
	for k, v := range obj(p["children"]) {
		node := findObject(nodes, "id", k)
		if r.run(obj(v), field(node, "flowId"), flows) {
			return true
		}
	}
	return false
}
func (r projectResource) task(p object) bool {
	pipe, mod := obj(p["pipeline"]), obj(p["graphModule"])
	if pipe["mode"] == "DEPLOY_ARTIFACT" {
		return false
	}
	for _, v := range []any{at(pipe, "definition", "repositoryId"), at(mod, "source", "repositoryId"), at(mod, "workspace", "repositoryId"), at(mod, "environmentFile", "repositoryId"), at(mod, "variables", "environmentFile", "repositoryId"), at(pipe, "graph", "variables", "environmentFile", "repositoryId")} {
		if r.matches("REPOSITORY", v) {
			return true
		}
	}
	for _, list := range [][]any{items(pipe["artifactSources"]), items(at(pipe, "definition", "nodes"))} {
		for _, v := range list {
			if r.matches("REPOSITORY", at(v, "repositoryId")) {
				return true
			}
		}
	}
	return false
}
