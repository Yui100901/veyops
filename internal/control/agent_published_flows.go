package control

import "strings"

// Published and draft views must filter the same repository and page scopes.
func (turn *chatTurn) canReadFlowIndex(flow object, project string, scopes map[string]proposalScope) bool {
	if !visibleAgentFlow(flow, turn.page) {
		return false
	}
	start := findObject(items(flow["nodes"]), "type", "START")
	var repos []string
	for _, source := range items(at(start, "start", "sources")) {
		repos = append(repos, field(obj(source), "repositoryId"))
	}
	return checkToolScope(scopes, "list_execution_flows", project, nil, repos) == nil
}

// Project the current published version inside the caller's signed read
// snapshot. Never forward a trigger DTO, raw graph, or webhook path to a model.
func (turn *chatTurn) publishedFlowIndex(q *request, project string, scopes map[string]proposalScope) (any, error) {
	rows, err := q.rows(`select g.published_version as version,v.definition_json from execution_graphs g
		join execution_graph_versions v on v.graph_id=g.id and v.version=g.published_version
		where g.project_id=? and v.retired_at is null and v.operation_plan_version_id is null`, project)
	if err != nil {
		return nil, err
	}
	out := []object{}
	resources := checkToolScope(scopes, "get_project", project, nil, nil) == nil && checkToolScope(scopes, "list_project_resources", project, nil, nil) == nil
	for _, row := range rows {
		def, err := parseObject(row["definition_json"])
		if err != nil {
			return nil, err
		}
		entries := map[string]object{}
		sources := map[string][]any{}
		for _, raw := range items(def["flows"]) {
			flow := obj(raw)
			if !turn.canReadFlowIndex(flow, project, scopes) {
				continue
			}
			start := findObject(items(flow["nodes"]), "type", "START")
			checkouts := items(at(start, "start", "sources"))
			id := field(flow, "id")
			service, _ := at(start, "start", "release", "serviceId").(string)
			entry := object{"id": id, "name": flow["name"], "serviceId": nullText(service), "version": row["version"],
				"manualAllowed": entryPermitted(graphStart{}, flow) == nil, "publishedTriggers": []object{}}
			if resources {
				// Explicit checkout branches help distinguish environments even
				// on manually launched flows. Do not infer a default from a name.
				branches := []object{}
				for _, raw := range checkouts {
					src := obj(raw)
					if turn.page["repositoryId"] != nil && turn.page["repositoryId"] != src["repositoryId"] {
						continue
					}
					if branch := configuredAgentBranch(src); branch != "" {
						branches = append(branches, object{"repositoryId": field(src, "repositoryId"), "branch": branch})
					}
				}
				if len(branches) > 0 {
					entry["checkoutBranches"] = branches
				}
				entry["artifactDefinitionIds"] = agentFlowOutputs(flow)
				inputs := []object{}
				for _, a := range items(at(start, "start", "artifacts")) {
					inputs = append(inputs, object{"artifactDefinitionId": at(a, "artifactDefinitionId"), "source": firstValue(at(a, "source"), "CURRENT")})
				}
				entry["artifactInputs"] = inputs
			}
			publishedRoutes(entry, flow)
			out = append(out, entry)
			entries[id] = entry
			sources[id] = checkouts
		}
		if len(entries) == 0 {
			continue
		}
		rules, err := q.rows(`select flow_id,kind,enabled,config_json from execution_graph_triggers
			where project_id=? and version=? order by created_at,id`, project, row["version"])
		if err != nil {
			return nil, err
		}
		for _, rule := range rules {
			id := field(rule, "flow_id")
			entry := entries[id]
			if entry == nil {
				continue
			}
			cfg, err := parseObject(rule["config_json"])
			if err != nil {
				return nil, err
			}
			if cfg["unpublished"] == true {
				continue
			}
			evidence := turn.publishedRule(q, rule, cfg, entries, sources[id], resources)
			entry["publishedTriggers"] = append(entry["publishedTriggers"].([]object), evidence)
		}
	}
	return out, nil
}

func (turn *chatTurn) publishedRule(q *request, rule, cfg object, entries map[string]object, sources []any, resources bool) object {
	needsApproval := rule["enabled"] == int64(1) && q.api.SharedGraph == nil && !approvedTrigger(cfg)
	evidence := object{"kind": rule["kind"], "enabled": rule["enabled"] == int64(1) && !needsApproval}
	if needsApproval {
		evidence["requiresAuthorization"] = true
	}
	switch rule["kind"] {
	case "UPSTREAM":
		evidence["upstreamStatus"] = firstValue(cfg["upstreamStatus"], "SUCCESS")
		if upstream := field(cfg, "upstreamFlowId"); entries[upstream] != nil {
			evidence["upstreamFlowId"] = upstream
		} else {
			evidence["upstreamUnavailable"] = true
		}
	case "CRON":
		evidence["cron"], evidence["timeZone"], evidence["cronMode"] = cfg["cron"], cfg["timeZone"], firstValue(cfg["cronMode"], "RUN")
	case "WEBHOOK":
		evidence["webhookProtocol"] = firstValue(cfg["webhookProtocol"], "SIGNED")
	}
	if resources && observesTriggerSource(rule["kind"], cfg) {
		turn.publishedTriggerSource(evidence, sources, cfg)
	}
	return evidence
}

// Describe the configured selector only. No checkout, repository probe, or
// claim about the last observed commit. Do not guess between multiple sources.
func (turn *chatTurn) publishedTriggerSource(dst object, sources []any, cfg object) {
	var source object
	if id := field(cfg, "sourceId"); id != "" {
		source = findObject(sources, "id", id)
	} else if len(sources) == 1 {
		source = obj(sources[0])
	}
	repo := field(source, "repositoryId")
	if repo == "" || cfg["repositoryId"] != nil && cfg["repositoryId"] != repo || turn.page["repositoryId"] != nil && turn.page["repositoryId"] != repo {
		return
	}
	dst["repositoryId"] = repo
	if pattern := field(cfg, "tagPattern"); pattern != "" {
		if validTagPattern(pattern) {
			dst["tagPattern"] = pattern
		}
	} else if source["ref"] == nil {
		dst["usesDefaultBranch"] = true
	} else if branch := configuredAgentBranch(source); branch != "" {
		dst["branch"] = branch
	}
}

func configuredAgentBranch(source object) string {
	ref := obj(source["ref"])
	if ref["kind"] == "BRANCH" && validRef(field(ref, "value")) {
		return field(ref, "value")
	}
	return ""
}

// Route edges are structural evidence. Never return condition expressions,
// case values or task bodies. JOIN considers only selected incoming edges.
func publishedRoutes(entry, flow object) {
	nodes := map[string]string{}
	for _, raw := range items(flow["nodes"]) {
		n := obj(raw)
		kind, _ := firstValue(n["operation"], n["type"]).(string)
		switch kind {
		case "PARALLEL", "CONDITION", "SWITCH", "JOIN":
			nodes[field(n, "id")] = kind
		}
	}
	if len(nodes) == 0 {
		return
	}
	routes := []object{}
	for _, raw := range items(flow["edges"]) {
		e := obj(raw)
		from, to := nodes[field(e, "from")], nodes[field(e, "to")]
		if from == "" && to != "JOIN" {
			continue
		}
		r := selectFields(e, "from", "to")
		if from != "" {
			r["fromType"] = from
		}
		if to == "JOIN" {
			r["toType"] = "JOIN"
			entry["joinPolicy"] = "ALL_SELECTED_BRANCHES"
		}
		when := field(e, "when")
		switch {
		case when == "TRUE" || when == "FALSE" || when == "DEFAULT":
			r["when"] = when
		case strings.HasPrefix(when, "CASE:"):
			r["when"] = "CASE"
		}
		routes = append(routes, r)
	}
	if len(routes) > 0 {
		entry["routes"] = routes
	}
}
