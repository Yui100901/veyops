package modules

import "testing"

func TestObservationModules(t *testing.T) {
	for _, tt := range []struct {
		list                                  string
		nodeLogs, upload, monitor, postEvents bool
	}{
		{"core,access,resources,nodes,logs", true, false, false, false},
		{"core,access,resources,credentials,nodes,logs,https,events", true, true, false, true},
		{"core,access,resources,credentials,nodes,mqtt,events", false, false, false, false},
		{"core,access,resources,credentials,nodes,servers,logs,monitor", true, false, true, false},
	} {
		p, e := Resolve(tt.list)
		if e != nil {
			t.Fatal(e)
		}
		if p.Route("GET", "/api/v1/nodes/{id}/logs") != tt.nodeLogs || p.Route("POST", "/api/v1/nodes/{id}/logs") != tt.upload ||
			p.Route("GET", "/api/v1/service-monitors/{service}/logs/entries") != tt.monitor || p.Allows("timer", "CollectDueServiceLogs") != tt.monitor ||
			p.Route("POST", "/api/v1/nodes/{id}/events") != tt.postEvents || p.Route("GET", "/api/v1/projects/{projectId}/events") || p.Allows("timer", "EventSweep") != p.Has("events") {
			t.Fatal(tt)
		}
	}
}
