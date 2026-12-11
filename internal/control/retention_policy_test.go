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
	exec("delete from environments where id=?", env)
	exec("delete from services where id=?", service)
}
