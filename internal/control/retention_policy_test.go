package control

import (
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func testRetentionPolicy(t *testing.T, q *request, project string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	const path = "artifact-retention/policy"
	service, env := uuid.NewString(), uuid.NewString()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := q.exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'retention','retention',0,0)", service, project)
	exec("insert into environments(id,project_id,name,slug,created_at,updated_at) values(?,?,'retention','retention',0,0)", env, project)
	t.Run("retired archive recovery", func(t *testing.T) { testRetiredArchives(t, q, project, service) })
	t.Run("archive retention preview", func(t *testing.T) { testArchivePreview(t, q, project, service, env, call, data) })
	t.Run("artifact archive download", func(t *testing.T) { testArtifactDownload(t, q, project, service, call) })
	check := func(query string, builds int, inherited bool) {
		t.Helper()
		p := data(call("GET", path+query, nil, 200))
		if p["maxBuilds"] != float64(builds) || p["inherited"] != inherited || p["maxDays"] != float64(30) {
			t.Fatal(p)
		}
	}
	check("", 20, false)
	scoped := "?serviceId=" + service + "&environmentId=" + env
	check(scoped, 20, true)
	for i, key := range []string{"artifacts:retention", "artifacts:retention:project:" + project, "artifacts:retention:service:" + service, "artifacts:retention:" + service + ":" + env} {
		exec("insert into system_settings(key,value_json,updated_at) values(?,?,0)", key, encode(object{"maxBuilds": i + 1, "maxDays": 30}))
		check(scoped, i+1, i != 3)
		defer exec("delete from system_settings where key=?", key)
	}
	call("GET", path+"?projectId="+uuid.NewString()+"&serviceId="+service, nil, 404)
	call("GET", path+"?serviceId="+service+"&environmentId="+uuid.NewString(), nil, 404)
	call("GET", path+"?environmentId="+env, nil, 400)
	call("GET", path+"?projectId=bad", nil, 400)
	policy := object{"maxBuilds": 1000, "maxDays": 3650}
	updated := data(call("PUT", path+scoped, policy, 200))
	if updated["maxDays"] != float64(3650) || updated["maxBuilds"] != float64(1000) || updated["inherited"] != false {
		t.Fatal(updated)
	}
	for _, invalid := range []object{{"maxBuilds": 1.5, "maxDays": 30}, {"maxBuilds": 1}, {"maxBuilds": 1, "maxDays": 3651}, {"maxBuilds": 1001, "maxDays": 1}} {
		call("PUT", path+scoped, invalid, 400)
	}
	call("PUT", path+"?projectId="+uuid.NewString()+"&serviceId="+service, policy, 404)
	call("DELETE", path, nil, 400)
	inherited := data(call("DELETE", path+scoped, nil, 200))
	if inherited["maxBuilds"] != float64(3) || inherited["inherited"] != true {
		t.Fatal(inherited)
	}
	check(scoped, 3, true)
	rows, err := q.rows("select details_json from audit_logs where action=? and resource_id=?", "artifact.retention.configure", "artifacts:retention:"+service+":"+env)
	if err != nil {
		t.Fatal(err)
	}
	resets := 0
	for _, row := range rows {
		detail, err := parseObject(row["details_json"])
		if err != nil {
			t.Fatal(err)
		}
		scope := obj(detail["scope"])
		if scope["serviceId"] != service || scope["environmentId"] != env {
			t.Fatal(detail)
		}
		if p, present := detail["policy"]; present && p == nil {
			resets++
		}
	}
	if len(rows) != 2 || resets != 1 {
		t.Fatal("expected one audited reset", rows)
	}
	call("PUT", path, object{"maxBuilds": 1, "maxDays": 30}, 200)
	check("", 1, false)
	testRetentionPin(t, q, project, service, call, data)
	exec("delete from environments where id=?", env)
	exec("delete from services where id=?", service)
}
