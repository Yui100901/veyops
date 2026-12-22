package modules

import (
	_ "embed"
	"strings"
)

//go:embed routes.tsv
var manifest string

var routeOwners = func() map[string]string {
	out := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(manifest), "\n") {
		f := strings.Split(line, "\t")
		if len(f) == 3 {
			out[f[1]] = f[0]
		}
	}
	return out
}()

// RouteOwner returns the owner of a registered template.
func RouteOwner(method, pattern string) string { return routeOwners[method+" "+pattern] }

// Route is evaluated on registered templates. Incoming IDs cannot affect the
// module decision and adding an undeclared route never implicitly enables it.
func (p *Plan) Route(method, pattern string) bool {
	if p == nil {
		return true
	}
	owner, ok := routeOwners[method+" "+pattern]
	if method == "POST" && pattern == "/api/v1/node-actions/{operation}/receipt" {
		return p.Receipt("actions") && p.Receipt("https")
	}
	// A read-only runtime inventory is shared with the monitor picker.
	// Never expose config, live logs or actions through this exception.
	if ok && method == "GET" && pattern == "/api/v1/servers/{id}/runtime-services" && p.Has("monitor") {
		return true
	}
	if !ok || !p.Has(owner) {
		return false
	}
	path := strings.TrimPrefix(pattern, "/api/v1/")
	switch {
	case owner == "monitor" && path == "service-monitor-events/{id}/changes":
		return p.Has("delivery")
	case owner == "monitor" && strings.HasPrefix(path, "service-monitor-responses/"):
		return p.Has("operations") && p.Has("flows")
	case owner == "monitor" && (strings.Contains(path, "external-jobs") || strings.Contains(path, "/discovery") || strings.HasPrefix(path, "service-addresses/") || strings.HasSuffix(path, "/workspace/monitors")):
		return p.Has("delivery")
	case (strings.HasPrefix(path, "projects/") || strings.HasPrefix(path, "ai/policies/projects/")) && !p.Has("projects"):
		return false
	case strings.HasPrefix(path, "projects/") && strings.Contains(path, "/resources/grants/") && strings.Contains(path, "/actions/"):
		return p.Has("actions")
	case owner == "logs" && (strings.HasPrefix(path, "nodes/") || strings.Contains(path, "/resources/grants/")):
		return p.Has("nodes") && (method != "POST" || path != "nodes/{id}/logs" || p.Has("https"))
	case owner == "logs":
		return p.Has("monitor") && (!strings.HasPrefix(path, "projects/") || p.Has("delivery"))
	case owner == "events" && strings.HasPrefix(path, "service-monitors/"):
		return p.Has("monitor")
	case owner == "events" && (strings.HasPrefix(path, "nodes/") || strings.Contains(path, "/resources/grants/")):
		return p.Has("nodes") && (method != "POST" || !strings.HasPrefix(path, "nodes/") || p.Has("https"))
	case strings.Contains(path, "/event-triggers"):
		return p.Has("events")
	case strings.Contains(path, "/property-rules"):
		return p.Has("events") && p.Has("telemetry")
	case strings.HasSuffix(path, "/ai-draft/apply"):
		return p.Has("flows")
	case strings.Contains(path, "/failure-handling"):
		return p.Has("delivery") && p.Has("operations")
	case strings.HasPrefix(path, "projects/") && strings.Contains(path, "/services/"):
		return p.Has("delivery")
	case method == "POST" && (strings.HasSuffix(path, "/reports") && strings.HasPrefix(path, "nodes/") || strings.HasSuffix(path, "/receipt") && strings.HasPrefix(path, "node-actions/")):
		return p.Has("https")
	case path == "notifications/flows":
		return p.Has("flows")
	}
	return true
}

func (p *Plan) Legacy(names []string) map[string]bool {
	out := map[string]bool{}
	for _, n := range names {
		if p.Allows("legacy", n) {
			out[n] = true
		}
	}
	return out
}
func (p *Plan) AllowsTool(name string) bool { return p.Has("ai") && p.Allows("tool", name) }
func (p *Plan) Resource(kind string) bool {
	if p == nil {
		return true
	}
	return p.Allows("resource", kind)
}
