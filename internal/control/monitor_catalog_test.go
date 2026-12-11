package control

import (
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func checkMonitorCatalog(t *testing.T, q *request, service, source, project string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	unconfigured := uuid.NewString()
	put("insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'fallback','fallback-monitor',0,0)", unconfigured, project)
	base := "service-monitors/"
	view := func(id string) object { return data(call("GET", base+id, nil, 200)) }
	if m := view(unconfigured); m["revision"] != float64(0) || m["serviceName"] != "fallback" || len(items(m["locations"])) != 0 {
		t.Fatal(m)
	}
	find := func() object {
		for _, v := range items(view(service)["locations"]) {
			if loc := obj(v); loc["id"] == source {
				return loc
			}
		}
		return nil
	}
	if loc := find(); loc["logsEnabled"] != true || obj(loc["observation"])["status"] != "PENDING" {
		t.Fatal(loc)
	}
	put(`insert into service_monitor_observations(location_id,status,message,instances_json,config_key,next_at,lease_until,checked_at) values(?,'RUNNING','live','[{"name":"fixture"}]','',0,0,321)`, source)
	obs := obj(find()["observation"])
	if instances := items(obs["instances"]); obs["checkedAt"] != float64(321) || len(instances) != 1 || obj(instances[0])["name"] != "fixture" {
		t.Fatal(obs)
	}
	put("update service_log_sources set removed_at=1 where id=?", source)
	if loc := find(); loc != nil {
		t.Fatal(loc)
	}
	put("update service_log_sources set removed_at=null where id=?", source)
	solo := uuid.NewString()
	put("insert into service_monitors(id,name,revision) values(?,'manual',3)", solo)
	put("update projects set deleted_at=1 where id=?", project)
	call("GET", base+service, nil, 404)
	call("GET", base+unconfigured, nil, 404)
	seen := false
	for _, v := range items(data(call("GET", "service-monitors", nil, 200))["items"]) {
		m := obj(v)
		if m["id"] == service || m["id"] == unconfigured {
			t.Fatal("archived project visible", m)
		}
		if m["id"] == solo {
			seen = m["serviceId"] == nil && m["revision"] == float64(3)
		}
	}
	if !seen {
		t.Fatal("standalone monitor missing")
	}
	put("update projects set deleted_at=null where id=?", project)
	put("delete from service_monitor_observations where location_id=?", source)
	put("delete from service_monitors where id=?", solo)
	put("delete from services where id=?", unconfigured)
}
