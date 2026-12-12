package control

import (
	"github.com/google/uuid"
	"net/http/httptest"
	"testing"
)

func archiveScenario(t *testing.T, q *request, user string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	project := data(call("POST", "projects", object{"name": "archive", "slug": "archive-guards", "services": []object{{"name": "web", "slug": "web"}}}, 201))
	pid := field(project, "id")
	sid := field(project["services"].([]any)[0].(object), "id")
	rid := uuid.NewString()
	if _, err := q.exec("insert into repositories(id,project_id,name,clone_url,default_branch,created_at,updated_at) values(?,?,'repo','https://example.test/s.git','',0,0)", rid, pid); err != nil {
		t.Fatal(err)
	}
	repoPath := "projects/" + pid + "/repositories/" + rid
	svcPath := "projects/" + pid + "/services/" + sid
	links := "services/" + sid + "/repositories"
	call("PUT", links, object{"repositories": []object{{"repositoryId": rid, "repoPath": "api", "isPrimary": true}}}, 200)
	call("PUT", links, object{"repositories": []object{{"repositoryId": uuid.NewString()}}}, 400)
	call("DELETE", repoPath, nil, 409)
	call("PUT", links, object{"repositories": []any{}}, 200)
	flow := object{"id": "entry", "name": "release", "model": "FLOW_V2", "nodes": []object{{"id": "entry", "name": "start", "type": "START", "start": object{"sources": []object{{"repositoryId": "https://example.test/s.git"}}, "release": object{"serviceId": sid}}}}}
	version := uuid.NewString()
	if _, e := q.exec("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,1,1,?,0,?)", version, pid, encode(object{"flows": []object{flow}}), user); e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{svcPath, repoPath} {
		call("DELETE", p, nil, 409)
	}
	run := uuid.NewString()
	if _, e := q.exec("insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at) values(?,?,?,1,'entry','release',?,'idempotent','a','b','{}','RUNNING',0)", run, pid, pid, user); e != nil {
		t.Fatal(e)
	}
	if _, e := q.exec("update execution_graph_versions set retired_at=1 where id=?", version); e != nil {
		t.Fatal(e)
	}
	call("DELETE", repoPath, nil, 409)
	if _, e := q.exec("update execution_flow_runs set status='SUCCESS' where id=?", run); e != nil {
		t.Fatal(e)
	}
	call("DELETE", repoPath, nil, 200)
	call("DELETE", svcPath, nil, 200)
	call("DELETE", repoPath, nil, 404)
	var count int
	if err := q.row("select count(*) from execution_flow_runs where id=? and status='SUCCESS'", run).Scan(&count); err != nil || count != 1 {
		t.Fatal("historical run lost", err)
	}
}
func TestTypedArchiveReferences(t *testing.T) {
	r := projectResource{"REPOSITORY", "repo-id", "https://example.test/repo.git"}
	parse := func(field string, val any) object { return object{field: val} }
	flow := object{"model": "FLOW_V1", "nodes": []any{object{"id": "build", "type": "BUILD", "shell": parse("command", "repo-id")}}}
	if r.flow(flow, nil) {
		t.Fatal("opaque script counted as reference")
	}
	flow["inputBindings"] = object{"build": object{"repository": object{"kind": "FIRST_AVAILABLE", "sources": []any{object{"kind": "VALUE", "value": "repo-id"}}}}}
	if !r.flow(flow, nil) {
		t.Fatal("typed fallback binding lost")
	}
	snapshot := object{"pipeline": object{"mode": "DEPLOY_ARTIFACT", "definition": parse("repositoryId", "repo-id")}}
	if r.task(snapshot) {
		t.Fatal("deployment provenance blocked archive")
	}
	p := object{"artifactIds": []any{"historical"}, "source": parse("repositoryId", "repo-id")}
	if r.plan(p, false) {
		t.Fatal("artifact-only plan blocked archive")
	}
	p["environmentFile"] = parse("repositoryId", "repo-id")
	if !r.plan(p, false) {
		t.Fatal("active environment file reference lost")
	}
}
