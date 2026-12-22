package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/modules"
)

func TestMonitorIsolation(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		var err error
		f.q.api.Plan, err = modules.Resolve("core,access,resources,nodes,credentials,servers,monitor")
		if err != nil {
			t.Fatal(err)
		}
		for _, query := range []string{f.q.sourceQuery(), f.q.incidentFrom(), f.q.liveLocations(), f.q.visibleNoticeMembers()} {
			if strings.Contains(query, "join projects") || strings.Contains(query, "join services") {
				t.Fatal(query)
			}
		}
		loc := object{"serverId": f.server, "type": "SYSTEMD", "selector": object{"kind": "SYSTEMD_UNIT", "unit": "monitor.service"}, "monitorEnabled": true, "alertsEnabled": true, "logsEnabled": true}
		create := object{"name": "独立采样", "locations": []object{loc}}
		f.api("POST", "service-monitors", create, 403)
		loc["logsEnabled"] = false
		id := field(f.create("service-monitors", create), "id")
		if id == "" || len(items(f.get("service-monitors")["items"])) != 1 {
			t.Fatal(id)
		}
		m := f.get("service-monitors/" + id)
		loc["logsEnabled"] = true
		loc["id"] = obj(items(m["locations"])[0])["id"]
		f.api("PATCH", "service-monitors/"+id, object{"locations": []object{loc}, "expectedRevision": 1}, 403)
		if f.get("service-monitors/" + id)["revision"] != float64(1) {
			t.Fatal("failed modification was committed")
		}
		f.api("GET", "service-monitor-queues", nil, 200)
		f.api("GET", "service-monitor-activity", nil, 200)
		f.api("GET", "service-monitors/"+id+"/events", nil, 200)
		f.api("GET", "resources/search?q=独立", nil, 200)
		f.api("DELETE", "service-monitors/"+id, nil, 200)
	})
}
