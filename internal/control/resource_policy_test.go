package control

import (
	"maps"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestResourcePolicy(t *testing.T) {
	controlDatabases(t, testResourcePolicy)
}

func testResourcePolicy(t *testing.T, driver, location string) {
	f := newRuleFixture(t, driver, location)
	router := chi.NewRouter()
	f.q.api.Register(router, map[string]bool{"auth": true, "servers": true, "execution-graphs": true}, "test")
	f.router = router
	adminCookie := f.token
	member, viewer, private, extra := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	f.put(t, `insert into users(id,username,password_hash,role,created_at,updated_at)
		values(?,'member','x','OPERATOR',0,0),(?,'viewer','x','VIEWER',0,0)`, member, viewer)
	f.put(t, `insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'secret project','other','u',1,1)`, private)
	f.put(t, `insert into servers(id,name,host,username,created_at,updated_at) values(?,'private server','private.test','fixture',0,0)`, extra)
	session := func() string {
		token := randomHex(32)
		f.put(t, `insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values(?,?,?,?,0)`, uuid.NewString(), member, tokenHash(token), now()+100000)
		return token
	}
	requestJSON := func(method, path string, body object, status int) object {
		t.Helper()
		return ruleResponse(t, f.call(t, method, path, body, nil), status)
	}
	get := func(path string) object {
		t.Helper()
		return requestJSON("GET", path, nil, 200)
	}
	save := func(path string, input object, status int) object {
		t.Helper()
		return requestJSON("PUT", path, input, status)
	}
	const envPath = "access/environments"
	scopePath := "users/" + member + "/access"
	before := session()
	initial := get(scopePath)
	if initial["restricted"] != false || initial["revision"] != "" || len(items(initial["serverIds"])) != 0 {
		t.Fatal("legacy user unexpectedly restricted", initial)
	}
	catalog := get("access/catalog")
	if len(items(catalog["servers"])) != 2 || len(items(catalog["projects"])) != 2 || strings.Contains(encode(catalog), "ssh-token") {
		t.Fatal("invalid administration catalog", catalog)
	}
	create := object{"projectId": f.project, "name": "qa", "flowIds": []string{"start"}, "serverIds": []string{f.server, extra}}
	bad := maps.Clone(create)
	bad["projectId"] = private
	save(envPath, bad, 400)
	bad["projectId"] = f.project
	bad["serverIds"] = []string{extra, extra}
	save(envPath, bad, 400)
	env := save(envPath, create, 200)
	id := field(env, "id")
	save(envPath, create, 409)
	grant := object{"restricted": true, "revision": "", "projectIds": []string{f.project}, "serverIds": []string{f.server}, "commandServerIds": []string{f.server}, "environmentIds": []string{id}, "runEnvironmentIds": []string{id}}
	bad = maps.Clone(grant)
	bad["projectIds"] = []string{private}
	save(scopePath, bad, 400)
	bad = maps.Clone(grant)
	bad["commandServerIds"] = []string{extra}
	save(scopePath, bad, 400)
	save("users/"+viewer+"/access", grant, 400)
	save("users/u/access", grant, 409)
	saved := save(scopePath, grant, 200)
	if saved["revision"] == "" || field(saved, "revision") != field(get(scopePath), "revision") {
		t.Fatal("missing grant revision")
	}
	save(scopePath, grant, 409)
	f.token = before
	requestJSON("GET", "access/workspace", nil, 401)
	f.token = session()
	memberCookie := f.token
	save(scopePath, grant, 403)
	requestJSON("GET", "access/catalog", nil, 403)
	requestJSON("GET", "audit", nil, 403)
	requestJSON("GET", "servers", nil, 403)
	requestJSON("GET", "projects/"+private+"/execution-graph", nil, 403)

	// Matching names alone must not grant another environment or actor's run.
	insertRun := func(actor, environment, server string, deleted any) {
		run := uuid.NewString()
		f.put(t, `insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,execution_server_id,deleted_at)
			values(?,?,?,1,'start','run',?,?,'r','c',?,'SUCCESS',0,?,?)`, run, f.project, f.project, actor, run, encode(object{"resourceEnvironmentId": environment}), server, deleted)
	}
	insertRun("u", id, f.server, nil)
	insertRun(member, uuid.NewString(), f.server, nil)
	insertRun(member, id, extra, nil)
	insertRun(member, id, f.server, 1)
	insertRun(member, id, f.server, nil)
	work := get("access/workspace")
	for _, key := range []string{"projects", "servers", "environments", "runs"} {
		if len(items(work[key])) != 1 {
			t.Fatalf("%s not isolated: %v", key, work)
		}
	}
	if strings.Contains(encode(work), extra) || strings.Contains(encode(work), private) || strings.Contains(encode(work), "second") || strings.Contains(encode(work), "127.0.0.1") || strings.Contains(encode(work), "credential") {
		t.Fatal("unassigned data exposed", work)
	}
	f.token = adminCookie
	edit := maps.Clone(env)
	edit["flowIds"] = []string{"start", "second"}
	save(envPath, edit, 409)
	edit = maps.Clone(env)
	edit["name"] = "staging"
	updated := save(envPath, edit, 200)
	save(envPath, edit, 409)
	requestJSON("DELETE", envPath+"/"+id+"?revision="+field(env, "revision"), nil, 409)
	requestJSON("DELETE", envPath+"/"+id+"?revision="+field(updated, "revision"), nil, 200)
	f.token = memberCookie
	work = get("access/workspace")
	if len(items(work["runs"])) != 0 || len(items(work["environments"])) != 0 || strings.Contains(encode(work), id) {
		t.Fatal("deleted scope still visible", work)
	}
	f.token = adminCookie
	clean := get(scopePath)
	if strings.Contains(encode(clean), id) {
		t.Fatal("stale grant in editor")
	}
	saved = save(scopePath, clean, 200)
	empty := save(scopePath, object{"restricted": true, "revision": saved["revision"]}, 200)
	f.token = session()
	work = get("access/workspace")
	if len(items(work["projects"]))+len(items(work["servers"]))+len(items(work["runs"])) != 0 {
		t.Fatal("empty grants became global", work)
	}
	f.token = adminCookie
	save(scopePath, object{"restricted": false, "revision": empty["revision"]}, 200)
	f.count(t, "audit_logs where action='user.access.update' and user_id='u' and resource_id=?", 4, member)
	f.count(t, "audit_logs where action like 'access.environment.%' and resource_id=?", 3, id)
	f.count(t, "system_settings where key=?", 0, resourceUserPrefix+member)
}
