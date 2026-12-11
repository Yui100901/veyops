package control

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testEnvironmentConfigReads(t *testing.T, q *request, p, svc, other string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	env := uuid.NewString()
	cross := uuid.NewString()
	for project, id := range map[string]string{p: env, other: cross} {
		put("insert into environments(id,project_id,name,slug,created_at,updated_at) values(?,?,'scope','scope',0,0)", id, project)
	}
	base := "environments/" + env + "/variables"
	serviceBase := "services/" + svc + "/environments/" + env
	cred := data(call("POST", "credentials", object{"name": "scoped variable fixture", "type": "API_KEY", "secret": object{"apiKey": "fixture-sensitive-value"}}, 201))
	put("insert into project_variables(id,project_id,key,value_text,is_secret,description) values(?,?,'DEFAULT','user',0,'inherited'),(?,?,'LOCAL','lower',0,'overridden')", uuid.NewString(), p, uuid.NewString(), p)
	put("insert into environment_variables(id,environment_id,key,value_text,is_secret,description) values(?,?,'LOCAL','upper',0,'override')", uuid.NewString(), env)
	put("insert into service_environment_variables(id,service_id,environment_id,key,credential_id,is_secret,description) values(?,?,?,'SECRET',?,1,'secret')", uuid.NewString(), svc, env, cred["id"])
	local := data(call("GET", base, nil, 200))
	secret := data(call("GET", serviceBase+"/variables", nil, 200))
	if len(field(local, "revision")) != 64 || local["revision"] == secret["revision"] || local["variables"].([]any)[0].(object)["value"] != "upper" {
		t.Fatal(local)
	}
	if row := secret["variables"].([]any)[0].(object); row["value"] != nil || row["credentialId"] != cred["id"] {
		t.Fatal("sensitive variable was not masked")
	}
	var inherited struct{ Data []object }
	if err := json.Unmarshal(call("GET", base+"/inherited", nil, 200).Body.Bytes(), &inherited); err != nil || len(inherited.Data) != 1 || inherited.Data[0]["key"] != "DEFAULT" {
		t.Fatal(inherited, err)
	}
	if data(call("POST", serviceBase+"/variables/SECRET/reveal", nil, 201))["value"] != "fixture-sensitive-value" {
		t.Fatal("failed to reveal")
	}
	var audit string
	if err := q.row("select details_json from audit_logs where resource_id=? and action='environment.variables.reveal'", env).Scan(&audit); err != nil || strings.Contains(audit, "fixture-sensitive-value") || !strings.Contains(audit, svc) {
		t.Fatal("incorrect reveal audit", err)
	}
	call("POST", base+"/LOCAL/reveal", nil, 404)
	if data(call("GET", serviceBase+"/config", nil, 200)) != nil {
		t.Fatal("expected absent config")
	}
	put(`insert into service_environment_configs(id,service_id,environment_id,health_check_json,target_selection_json,created_at,updated_at) values(?,?,?,? ,?,0,0)`, uuid.NewString(), svc, env, `{"command":"health"}`, `{"serverIds":[],"groupIds":[],"maxParallel":2,"strategy":"PARALLEL","failurePolicy":"STOP"}`)
	config := data(call("GET", serviceBase+"/config", nil, 200))
	if config["healthCheckCommand"] != "health" || config["maxParallel"] != float64(2) || config["releasePolicy"].(object)["rollbackMode"] != "OFF" {
		t.Fatal(config)
	}
	call("GET", "services/"+svc+"/environments/"+cross+"/variables", nil, 400)
	// Keep the shared project fixture available for the following deletion checks.
	put("delete from service_environment_configs where service_id=? and environment_id=?", svc, env)
	put("delete from project_variables where project_id=? and key in ('DEFAULT','LOCAL')", p)
}
