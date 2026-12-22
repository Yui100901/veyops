package modules

import "testing"

func TestMonitorBoundaries(t *testing.T) {
	for _, extra := range []string{"", ",notifications,logs", ",projects,flows"} {
		p, err := Resolve("core,access,resources,nodes,credentials,servers,monitor" + extra)
		if err != nil {
			t.Fatal(err)
		}
		if !p.Route("GET", "/api/v1/servers/{id}/runtime-services") || !p.Route("POST", "/api/v1/service-monitors") || !p.Allows("timer", "SampleServices") {
			t.Fatal("read-only inventory or monitoring unavailable")
		}
		for method, paths := range map[string][]string{
			"GET":  {"servers/{id}/runtime-services/actions", "servers/{id}/runtime-services/container-config", "service-monitors/{id}/discovery", "projects/{project}/workspace/monitors", "service-monitor-events/{id}/changes", "service-addresses/{id}/probe", "external-jobs/{id}/history"},
			"POST": {"commands/execute", "servers/{id}/runtime-services/actions", "external-jobs/{id}/report", "projects/{project}/services"},
		} {
			for _, path := range paths {
				if p.Route(method, "/api/v1/"+path) {
					t.Fatal("unexpected route", method, path)
				}
			}
		}
		for _, timer := range []string{"SampleDueAddresses", "DiscoverRuntimes", "AdvanceExternalJobs"} {
			if p.Allows("timer", timer) {
				t.Fatal("unexpected timer", timer)
			}
		}
		if p.Allows("timer", "CollectDueServiceLogs") != p.Has("logs") {
			t.Fatal("log timer")
		}
	}
}
