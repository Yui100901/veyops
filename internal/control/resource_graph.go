package control

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Only typed ports and execution snapshots carry resource identities. Never
// search free text, commands, secret values or arbitrary JSON for an ID.
type referenceList []object

func withSource(src object, pairs ...any) object {
	row := maps.Clone(src)
	for i := 0; i < len(pairs); i += 2 {
		k := pairs[i].(string)
		if pairs[i+1] == nil || pairs[i+1] == "" {
			delete(row, k)
		} else {
			row[k] = pairs[i+1]
		}
	}
	return row
}
func identity(v any) string {
	if m := obj(v); m != nil {
		v = firstValue(m["id"], m["serviceId"], m["artifactId"])
	}
	s, _ := v.(string)
	return s
}
func (l *referenceList) add(src object, kind string, v any) {
	if a, ok := v.([]any); ok {
		for _, x := range a {
			l.add(src, kind, x)
		}
		return
	}
	if id := identity(v); id != "" && !(kind == "REPOSITORY" && id == "00000000-0000-4000-8000-000000000000") {
		*l = append(*l, withSource(src, "resourceType", kind, "resourceId", id))
	}
}
func (l *referenceList) sel(s object, v any) {
	l.add(s, "SERVER", at(v, "serverIds"))
	l.add(s, "SERVER_GROUP", at(v, "groupIds"))
	l.add(s, "LEGACY_TARGET", at(v, "targetId"))
}
func (l *referenceList) typed(s object, k, id string, v any) {
	s = withSource(s, "fieldId", id)
	switch k {
	case "TARGETS":
		if a, ok := v.([]any); ok {
			for _, t := range a {
				l.sel(s, t)
			}
		} else {
			l.sel(s, v)
		}
	case "REPOSITORY", "SERVICE", "ENVIRONMENT", "ENVIRONMENT_SET", "ARTIFACT", "CREDENTIAL":
		l.add(s, k, v)
	}
}
func (l *referenceList) binding(s object, k, id string, v any) {
	switch at(v, "kind") {
	case "VALUE":
		l.typed(s, k, id, at(v, "value"))
	case "CREDENTIAL":
		l.add(withSource(s, "fieldId", id), "CREDENTIAL", at(v, "credentialId"))
	case "PROJECT_VALUE":
		l.add(withSource(s, "fieldId", id), "SERVER", at(v, "serverId"))
	case "FIRST_AVAILABLE":
		for _, b := range items(at(v, "sources")) {
			l.binding(s, k, id, b)
		}
	}
}

func (l *referenceList) simple(s, n object) {
	start, end := obj(n["start"]), obj(n["finish"])
	s = withSource(s, "nodeId", n["id"], "nodeName", n["name"], "serviceId", at(start, "release", "serviceId"))
	add := func(f, k string, v any) { l.add(withSource(s, "fieldId", f), k, v) }
	for _, r := range items(start["sources"]) {
		add("start.sources."+field(obj(r), "id")+".repositoryId", "REPOSITORY", at(r, "repositoryId"))
		for i, m := range items(at(r, "submodules")) {
			add(fmt.Sprintf("start.sources.%s.submodules.%d.repositoryId", field(obj(r), "id"), i), "REPOSITORY", at(m, "repositoryId"))
		}
	}
	exec := obj(start["execution"])
	if exec["location"] != "MANAGER" {
		add("start.execution.serverId", "SERVER", exec["serverId"])
		add("start.execution.serverId", "SERVER", exec["serverIds"])
		add("start.execution.groupId", "SERVER_GROUP", exec["groupId"])
	}
	if start["environmentEntries"] != nil {
		for i, v := range items(start["environmentEntries"]) {
			f := fmt.Sprintf("start.environmentEntries.%d.", i)
			switch at(v, "kind") {
			case "SET":
				add(f+"environmentSetId", "ENVIRONMENT_SET", at(v, "environmentSetId"))
			case "VARIABLE":
				add(f+"credentialId", "CREDENTIAL", at(v, "credentialId"))
			}
		}
	} else {
		add("start.environmentSetId", "ENVIRONMENT_SET", start["environmentSetId"])
		for _, v := range items(start["variables"]) {
			add("start.variables."+field(obj(v), "key")+".credentialId", "CREDENTIAL", at(v, "credentialId"))
		}
	}
	add("start.release.serviceId", "SERVICE", at(start, "release", "serviceId"))
	l.sel(withSource(s, "fieldId", "start.release.targets"), at(start, "release", "targets"))
	add("start.release.artifactId", "ARTIFACT", at(start, "release", "artifactId"))
	for i, v := range items(start["artifacts"]) {
		f := fmt.Sprintf("start.artifacts.%d.", i)
		add(f+"artifactDefinitionId", "ARTIFACT_DEFINITION", at(v, "artifactDefinitionId"))
		add(f+"defaultArtifactId", "ARTIFACT", at(v, "defaultArtifactId"))
		add(f+"artifactId", "ARTIFACT", at(v, "artifactId"))
	}
	for i, v := range items(end["artifacts"]) {
		f := fmt.Sprintf("finish.artifacts.%d.", i)
		add(f+"artifactDefinitionId", "ARTIFACT_DEFINITION", at(v, "artifactDefinitionId"))
		add(f+"pushRegistryId", "REGISTRY", at(v, "pushRegistryId"))
	}
	for i, v := range items(end["images"]) {
		add(fmt.Sprintf("finish.images.%d.registryId", i), "REGISTRY", at(v, "registryId"))
	}
}

var legacyPorts = map[string]string{
	"CHECKOUT":          "repository:REPOSITORY version:GIT_REF fetchMode:GIT_FETCH_MODE",
	"LOAD_ENV":          "workspace:WORKSPACE environment:ENVIRONMENT source:SOURCE",
	"SHELL":             "workspace:WORKSPACE source:SOURCE service:SERVICE environment:ENVIRONMENT targets:TARGETS variables:VARIABLES",
	"CHECK":             "workspace:WORKSPACE source:SOURCE service:SERVICE environment:ENVIRONMENT targets:TARGETS variables:VARIABLES",
	"BUILD":             "repository:REPOSITORY version:GIT_REF source:SOURCE workspace:WORKSPACE variables:VARIABLES review:REVIEW service:SERVICE environment:ENVIRONMENT targets:TARGETS",
	"REGISTER_ARTIFACT": "workspace:WORKSPACE path:PATH image:IMAGE service:SERVICE environment:ENVIRONMENT",
	"DEPLOY_ARTIFACT":   "artifact:ARTIFACT review:REVIEW service:SERVICE environment:ENVIRONMENT targets:TARGETS",
	"ROLLBACK_ARTIFACT": "artifact:ARTIFACT review:REVIEW afterRelease:RELEASE service:SERVICE environment:ENVIRONMENT targets:TARGETS",
	"HEALTH_CHECK":      "release:RELEASE targets:TARGETS", "SOURCE_REVIEW": "source:SOURCE artifact:ARTIFACT", "CONDITION": "value:TEXT", "SWITCH": "value:TEXT",
}

func graphRefPorts(n object, flows map[string]object) map[string]string {
	k := field(n, "type")
	declared := n["declaredPorts"] == true
	if k == "FUNCTION" {
		k = field(n, "operation")
		declared = true
	}
	p := map[string]string{}
	if k == "SOURCE_REVIEW" && at(n, "approval", "buildNodeId") != nil {
		return p
	}
	for _, pair := range strings.Fields(legacyPorts[k]) {
		key, kind, _ := strings.Cut(pair, ":")
		p[key] = kind
	}
	add := func(fs []any) {
		for _, v := range fs {
			id := field(obj(v), "id")
			if _, exists := p[id]; !exists {
				p[id] = field(obj(v), "type")
			}
		}
	}
	if n["type"] == "BUILD" {
		for _, v := range items(at(n, "build", "dependencies")) {
			if alias, ok := v.(string); ok {
				p["dependency_"+alias] = "WORKSPACE"
			}
		}
	}
	if k == "FLOW_CALL" {
		add(startInputs(flows[field(n, "flowId")]))
	}
	if k == "SHELL" || k == "CHECK" {
		if strings.TrimSpace(field(obj(n["shell"]), "artifactPath")) != "" {
			p["artifact"] = "ARTIFACT"
		}
		if declared && n["inputs"] != nil {
			add(items(n["inputs"]))
		} else {
			add(items(at(n, "shell", "params")))
		}
	}
	return p
}

func (l *referenceList) legacy(s, n, flow object, flows map[string]object) {
	add := func(f, k string, v any) { l.add(withSource(s, "fieldId", f), k, v) }
	if at(n, "environmentSet", "mode") == "FIXED" {
		add("environmentSet", "ENVIRONMENT_SET", at(n, "environmentSet", "environmentSetId"))
	}
	add("repository", "REPOSITORY", firstValue(at(n, "checkout", "repositoryId"), at(n, "build", "repositoryId"), at(n, "delivery", "build", "repositoryId")))
	if at(n, "deploy", "composeSource", "kind") == "REPOSITORY_FILE" {
		add("composeSource", "REPOSITORY", at(n, "deploy", "composeSource", "repositoryId"))
	}
	add("registryId", "REGISTRY", firstValue(at(n, "build", "registryId"), at(n, "delivery", "build", "registryId")))
	add("serverId", "SERVER", at(n, "shell", "serverId"))
	add("service", "SERVICE", at(n, "delivery", "serviceId"))
	for _, fs := range [][]any{items(n["inputs"]), items(at(n, "shell", "params"))} {
		for _, v := range fs {
			f := obj(v)
			l.typed(s, field(f, "type"), field(f, "id"), f["defaultValue"])
			if f["type"] == "ENVIRONMENT_SET" {
				l.typed(s, "ENVIRONMENT_SET", field(f, "id"), f["options"])
			}
		}
	}
	id := field(n, "id")
	bindings := at(flow, "inputBindings", id)
	if at(flow, "compiled", "presetResourceGroups") == true {
		bindings = at(flow, "compiled", "nodes", id, "inputBindings")
	}
	for k, kind := range graphRefPorts(n, flows) {
		l.typed(s, kind, k, at(n, "inputDefaults", k))
		l.binding(s, kind, k, at(bindings, k))
	}
	for k, v := range obj(at(flow, "environmentBindings", id)) {
		l.binding(s, "TEXT", k, v)
	}
	if n["type"] == "END" {
		for _, f := range items(n["outputs"]) {
			id := field(obj(f), "id")
			l.binding(s, field(obj(f), "type"), id, at(flow, "outputBindings", id))
		}
	}
}

// An unresolved runtime binding supersedes a later fallback at authoring time.
func authoredRefScope(binding object, fields []any, kind, fallback string) string {
	var resolve func(object) (string, bool)
	resolve = func(b object) (string, bool) {
		switch b["kind"] {
		case "VALUE":
			v := b["value"]
			if v == nil {
				return "", false
			}
			if a, ok := v.([]any); ok && len(a) == 0 {
				return "", false
			}
			return identity(v), true
		case "INPUT":
			f := findObject(fields, "id", b["fieldId"])
			if f["type"] == kind && f["multiple"] != true {
				return identity(f["defaultValue"]), true
			}
			return "", true
		case "CONTEXT":
			if kind == "SERVICE" && b["fieldId"] == "serviceId" || kind == "ENVIRONMENT" && b["fieldId"] == "environmentId" {
				return fallback, true
			}
			return "", true
		case "FIRST_AVAILABLE":
			for _, v := range items(b["sources"]) {
				if id, resolved := resolve(obj(v)); resolved {
					return id, true
				}
			}
		case "OUTPUT":
			return "", true
		}
		return "", false
	}
	if id, defined := resolve(binding); defined {
		return id
	}
	return fallback
}
func defaultRefScope(fields []any, kind string) string {
	var match object
	for _, v := range fields {
		f := obj(v)
		if f["type"] == kind && f["multiple"] != true {
			if match != nil {
				return ""
			}
			match = f
		}
	}
	return identity(match["defaultValue"])
}
func (l *referenceList) flowRefs(s, f object, flows map[string]object) {
	s = withSource(s, "flowId", f["id"], "flowName", f["name"])
	start := findObject(items(f["nodes"]), "type", "START")
	if f["model"] != "FLOW_V2" && at(f, "compiled", "presetResourceGroups") != true {
		l.add(withSource(s, "nodeId", start["id"], "nodeName", start["name"], "fieldId", "service"), "SERVICE", f["serviceId"])
		s = withSource(s, "serviceId", f["serviceId"])
	}
	fields := items(start["inputs"])
	svc := field(s, "serviceId")
	if svc == "" {
		svc = defaultRefScope(fields, "SERVICE")
	}
	env := defaultRefScope(fields, "ENVIRONMENT")
	for _, v := range items(f["nodes"]) {
		n := obj(v)
		if f["model"] == "FLOW_V2" {
			l.simple(s, n)
		} else {
			id := field(n, "id")
			bindings := obj(at(f, "inputBindings", id))
			if at(f, "compiled", "presetResourceGroups") == true {
				bindings = obj(at(f, "compiled", "nodes", id, "inputBindings"))
			}
			nodeSource := withSource(s, "nodeId", id, "nodeName", n["name"])
			for _, scope := range []struct{ key, kind, def string }{{"service", "SERVICE", svc}, {"environment", "ENVIRONMENT", env}} {
				fallback := identity(at(n, "inputDefaults", scope.key))
				if fallback == "" {
					fallback = scope.def
				}
				nodeSource = withSource(nodeSource, scope.key+"Id", authoredRefScope(obj(bindings[scope.key]), fields, scope.kind, fallback))
			}
			l.legacy(nodeSource, n, f, flows)
		}
	}
}
func selectedFlows(flows map[string]object, id string) []object {
	seen := map[string]bool{}
	queue := []string{id}
	var out []object
	for len(queue) > 0 {
		k := queue[0]
		queue = queue[1:]
		f := flows[k]
		if seen[k] || f == nil {
			continue
		}
		seen[k] = true
		out = append(out, f)
		for _, n := range items(f["nodes"]) {
			if at(n, "type") == "FLOW_CALL" {
				queue = append(queue, field(obj(n), "flowId"))
			}
		}
	}
	return out
}
func (l *referenceList) graph(s, d object) {
	flows := graphFlows(d)
	seen := map[string]bool{}
	for _, v := range items(d["flows"]) {
		f := obj(v)
		l.flowRefs(s, f, flows)
		for _, n := range items(f["nodes"]) {
			seen[field(obj(n), "id")] = true
		}
	}
	if s["state"] != "DRAFT" {
		return
	}
	c := obj(d["canvas"])
	by := map[string]object{}
	for _, k := range []string{"nodes", "templates"} {
		for _, v := range items(c[k]) {
			n := obj(v)
			id := field(n, "id")
			if k == "nodes" {
				by[id] = n
				if seen[id] {
					continue
				}
			}
			if firstValue(c["model"], n["model"]) == "FLOW_V2" {
				l.simple(s, n)
			} else {
				l.legacy(withSource(s, "nodeId", id, "nodeName", n["name"]), n, nil, flows)
			}
		}
	}
	for _, v := range items(c["endpoints"]) {
		ep := obj(v)
		id := field(ep, "startId")
		st := by[id]
		if flows[id] != nil || firstValue(c["model"], st["model"]) == "FLOW_V2" {
			continue
		}
		ids := []string{id}
		for k := range obj(ep["inputBindings"]) {
			ids = append(ids, k)
		}
		ids = append(ids, field(ep, "endId"))
		nodes := []any{}
		for _, k := range distinct(ids) {
			if n := by[k]; n != nil {
				nodes = append(nodes, n)
			}
		}
		l.flowRefs(s, withSource(ep, "id", id, "name", firstValue(st["name"], id), "nodes", nodes), flows)
	}
}

// Simplified flows generate artifact parameters independently of START.inputs.
// Triggers and saved runs use the same keys, including historical definitions.
func referenceInputs(flow object) []any {
	if flow["model"] != "FLOW_V2" {
		return startInputs(flow)
	}
	nodes := items(flow["nodes"])
	start := obj(findObject(nodes, "type", "START")["start"])
	var fields []any
	add := func(id string) { fields = append(fields, object{"id": id, "type": "ARTIFACT"}) }
	if at(start, "release", "artifactSource") == "RUN_PARAMETER" {
		add("artifactId")
	}
	if slices.ContainsFunc(nodes, func(node any) bool {
		return at(node, "start", "artifacts") != nil || at(node, "finish", "artifacts") != nil
	}) {
		runtime := catalogRuntime(flow)
		if runtime["supportsWorkspaceInput"] == true && runtime["needsWorkspaceInput"] == false {
			add("workspaceArtifactId")
		}
	}
	for _, input := range items(start["artifacts"]) {
		if at(input, "source") == "RUN_PARAMETER" {
			add("artifact:" + identity(firstValue(at(input, "key"), at(input, "artifactDefinitionId"))))
		}
	}
	if len(fields) == 0 {
		return startInputs(flow)
	}
	return fields
}

func (l *referenceList) triggerRefs(s, config object, flows map[string]object) {
	s = withSource(s, "triggerId", s["sourceId"])
	for _, grant := range items(config["buildGrants"]) {
		l.add(withSource(s, "nodeId", at(grant, "nodeId")), "CREDENTIAL", at(grant, "credentialId"))
	}
	for _, v := range []struct{ k, t string }{{"repositoryId", "REPOSITORY"}, {"credentialId", "CREDENTIAL"}} {
		l.add(withSource(s, "fieldId", v.k), v.t, config[v.k])
	}
	id := field(s, "flowId")
	for _, v := range referenceInputs(flows[id]) {
		f := obj(v)
		k := field(f, "id")
		m := at(config, "parameterMappings", k)
		if at(m, "source") == "VALUE" {
			l.typed(s, field(f, "type"), k, at(m, "value"))
		}
	}
	for _, f := range selectedFlows(flows, id) {
		l.flowRefs(s, f, flows)
	}
}

func (l *referenceList) secretVars(s object, v any) {
	for _, id := range obj(at(v, "secretVariables")) {
		l.add(s, "CREDENTIAL", id)
	}
}
func (l *referenceList) taskRefs(s, p object) {
	for _, v := range items(p["targets"]) {
		l.add(withSource(s, "serverNameSnapshot", at(v, "name"), "hostSnapshot", at(v, "host"), "portSnapshot", at(v, "port")), "SERVER", at(v, "id"))
		l.add(s, "CREDENTIAL", at(v, "credentialId"))
	}
	pipe, mod := obj(p["pipeline"]), obj(p["graphModule"])
	l.add(s, "LEGACY_TARGET", pipe["targetId"])
	l.add(s, "SERVER_GROUP", at(pipe, "targetSelection", "groupIds"))
	l.add(s, "SERVER", pipe["targetMemberIds"])
	if s["state"] == "HISTORY" || pipe["mode"] != "DEPLOY_ARTIFACT" {
		for _, v := range []any{at(pipe, "definition", "repositoryId"), at(mod, "source", "repositoryId"), at(mod, "workspace", "repositoryId"), at(mod, "environmentFile", "repositoryId"), at(mod, "variables", "environmentFile", "repositoryId"), at(pipe, "graph", "variables", "environmentFile", "repositoryId")} {
			l.add(s, "REPOSITORY", v)
		}
		for _, v := range items(pipe["artifactSources"]) {
			l.add(s, "REPOSITORY", at(v, "repositoryId"))
		}
		for _, n := range items(at(pipe, "definition", "nodes")) {
			l.add(s, "REPOSITORY", at(n, "repositoryId"))
			for _, v := range items(at(n, "variables")) {
				l.add(s, "CREDENTIAL", at(v, "credentialId"))
			}
		}
		l.add(s, "CREDENTIAL", at(pipe, "repository", "credentialId"))
		l.add(s, "CREDENTIAL", at(mod, "source", "access", "credential_id"))
		for _, v := range obj(pipe["nodeSources"]) {
			l.add(s, "CREDENTIAL", at(v, "credentialId"))
		}
	}
	l.add(s, "ARTIFACT", pipe["deploymentArtifacts"])
	l.add(s, "REGISTRY", at(pipe, "definition", "registryId"))
	l.add(s, "CREDENTIAL", at(pipe, "registry", "credentialId"))
	l.secretVars(s, pipe)
	l.secretVars(s, p["environment"])
	l.secretVars(s, at(mod, "shell", "parameters"))
}
func (l *referenceList) prepared(s, p object, deploy bool) {
	s = withSource(s, "nodeId", firstValue(p["nodeId"], s["nodeId"]), "serviceId", firstValue(p["serviceId"], s["serviceId"]), "environmentId", firstValue(p["environmentId"], s["environmentId"]))
	l.sel(s, p)
	l.sel(s, p["targetSelection"])
	l.add(s, "ARTIFACT", p["artifactIds"])
	l.add(s, "ARTIFACT", at(p, "artifact", "instances"))
	l.add(s, "SERVER_GROUP", at(p, "targetInputs", "groupIds"))
	l.add(s, "LEGACY_TARGET", at(p, "targetInputs", "targetId"))
	l.sel(s, at(p, "configuration", "targetSelection"))
	l.add(s, "LEGACY_TARGET", at(p, "configuration", "legacyTargetId"))
	l.add(withSource(s, "serverNameSnapshot", p["serverName"]), "SERVER", p["serverId"])
	l.add(s, "SERVICE", p["serviceId"])
	l.add(s, "ENVIRONMENT", p["environmentId"])
	l.add(s, "REGISTRY", at(p, "profile", "definition", "registryId"))
	l.add(s, "REPOSITORY", at(p, "environmentFile", "repositoryId"))
	l.add(s, "REPOSITORY", at(p, "profile", "delivery", "composeSource", "repositoryId"))
	if s["state"] == "HISTORY" || (!deploy && p["type"] != "DEPLOY_ARTIFACT" && p["type"] != "ROLLBACK_ARTIFACT" && len(items(p["artifactIds"])) == 0) {
		l.add(s, "REPOSITORY", firstValue(at(p, "source", "repositoryId"), at(p, "profile", "definition", "repositoryId")))
		l.add(s, "CREDENTIAL", at(p, "source", "access", "credential_id"))
		for _, v := range items(p["sourceSnapshot"]) {
			l.add(s, "REPOSITORY", at(v, "repositoryId"))
		}
	}
	l.secretVars(s, p["environment"])
	l.secretVars(s, at(p, "profile", "graphVariables"))
	for _, a := range items(p["alternatives"]) {
		l.prepared(s, obj(a), deploy)
	}
}
func (l *referenceList) runRefs(s, p object, flows map[string]object) {
	f := flows[field(s, "flowId")]
	s = withSource(s, "flowName", f["name"])
	simple := obj(p["simplified"])
	input := obj(p["inputs"])
	l.sel(s, input)
	l.add(s, "ARTIFACT", input["artifactIds"])
	l.add(s, "ARTIFACT", at(simple, "release", "artifactId"))
	l.add(withSource(s, "fieldId", "workspaceArtifactId"), "ARTIFACT", at(simple, "workspaceSource", "artifactId"))
	l.add(s, "ENVIRONMENT_SET", p["environmentSet"])
	for i, v := range items(simple["environmentEntries"]) {
		key := fmt.Sprintf("start.environmentEntries.%d.", i)
		if at(v, "kind") == "SET" {
			l.add(withSource(s, "fieldId", key+"environmentSetId"), "ENVIRONMENT_SET", at(v, "id"))
		} else if at(v, "kind") == "FILE" {
			l.add(withSource(s, "fieldId", key+"sourceId"), "REPOSITORY", at(v, "repositoryId"))
		}
	}
	l.add(withSource(s, "fieldId", "start.dotenv.sourceId"), "REPOSITORY", at(simple, "dotenv", "repositoryId"))
	for k := range obj(p["credentials"]) {
		l.add(s, "CREDENTIAL", k)
	}
	l.secretVars(s, p["frozenEnvironment"])
	l.secretVars(s, simple["environment"])
	for i, v := range items(simple["artifactInputs"]) {
		l.add(withSource(s, "fieldId", fmt.Sprintf("start.artifacts.%d.artifactId", i)), "ARTIFACT", at(v, "artifactId"))
		l.add(withSource(s, "fieldId", fmt.Sprintf("start.artifacts.%d.sourceServerId", i)), "SERVER", at(v, "sourceServerId"))
	}
	for _, v := range items(simple["imageOutputs"]) {
		l.add(s, "REGISTRY", at(v, "push", "registryId"))
	}
	l.sel(s, simple["buildSelection"])
	l.sel(s, at(simple, "release", "targets"))
	for _, v := range []any{at(simple, "placement", "target", "id"), at(simple, "workspaceSource", "serverId"), at(simple, "release", "serverIds")} {
		l.add(s, "SERVER", v)
	}
	l.add(s, "CREDENTIAL", at(simple, "placement", "target", "credentialId"))
	for _, v := range items(simple["sources"]) {
		l.add(s, "REPOSITORY", at(v, "source", "repositoryId"))
		l.add(s, "CREDENTIAL", at(v, "source", "access", "credential_id"))
		for _, m := range items(at(v, "source", "submodules")) {
			l.add(s, "REPOSITORY", at(m, "repositoryId"))
			l.add(s, "CREDENTIAL", at(m, "access", "credential_id"))
		}
	}
	if s["state"] == "HISTORY" {
		l.add(s, "REPOSITORY", at(p, "trigger", "repositoryId"))
	}
	for _, v := range referenceInputs(f) {
		key := field(obj(v), "id")
		l.typed(s, field(obj(v), "type"), key, at(input, "parameters", key))
	}
	for k, v := range obj(firstValue(p["plans"], p["deliveries"])) {
		id := k[strings.LastIndex(k, ":")+1:]
		n := findObject(items(f["nodes"]), "id", id)
		l.prepared(withSource(s, "nodeId", id), obj(v), slices.Contains([]string{"DEPLOY_ARTIFACT", "ROLLBACK_ARTIFACT"}, field(n, "type")))
	}
	for k, v := range obj(p["children"]) {
		called := findObject(items(f["nodes"]), "id", k)
		l.runRefs(withSource(s, "flowId", called["flowId"]), obj(v), flows)
	}
}
