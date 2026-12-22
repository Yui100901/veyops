package graphdraft

import "slices"

// Absence preserves every pre-policy entry point. An explicit empty list is
// a paused entry. Resource events must always be enabled explicitly.
var entrySources = []string{"MANUAL", "API", "WEBHOOK", "CRON", "UPSTREAM", "FLOW_CALL", "RESOURCE_EVENT"}

func EntrySources(flow Object) []string {
	nodes, _ := flow["nodes"].([]any)
	for _, v := range nodes {
		n, _ := v.(Object)
		if n["type"] != "START" {
			continue
		}
		start, _ := n["start"].(Object)
		raw, ok := start["allowedSources"]
		if !ok {
			return slices.Clone(entrySources[:6])
		}
		allowed, ok := raw.([]any)
		if !ok || len(allowed) > len(entrySources) {
			return []string{}
		}
		out := []string{}
		for _, v := range allowed {
			k, _ := v.(string)
			if !slices.Contains(entrySources, k) || slices.Contains(out, k) {
				return []string{}
			}
			out = append(out, k)
		}
		return out
	}
	return []string{}
}
