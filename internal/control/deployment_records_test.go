package control

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func testReleaseHistory(t *testing.T, q *request, project, service, env, host, report string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	put := func(stmt string, args ...any) {
		t.Helper()
		if _, err := q.exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	pipe, ver, run, task, target, record := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	put("insert into pipelines(id,project_id,service_id,name,created_at,updated_at) values(?,?,?,'history fixture',0,0)", pipe, project, service)
	put("insert into pipeline_versions(id,pipeline_id,version,definition_json,created_by,created_at) select ?,?,1,'{}',created_by,0 from projects where id=?", ver, pipe, project)
	put("insert into tasks(id,name,task_type,status,payload_json,created_by,created_at,updated_at) select ?,'history fixture','PIPELINE','SUCCESS','{}',created_by,0,0 from projects where id=?", task, project)
	put("insert into pipeline_runs(id,task_id,pipeline_id,pipeline_version_id,project_id,service_id,environment_id,git_ref,commit_sha,build_location_snapshot,artifact_type_snapshot,created_at) values(?,?,?,?,?,?,?,'main','abc123','TARGET','DIRECTORY',0)", run, task, pipe, ver, project, service, env)
	put("insert into task_targets(id,task_id,server_id,server_name_snapshot,host_snapshot,status) values(?,?,?,'snapshot','historical.test','SUCCESS')", target, task, host)
	put("insert into deployment_records(id,pipeline_run_id,task_target_id,service_id,environment_id,server_id,status,started_at,release_scope_key) values(?,?,?,?,?,?,'SUCCESS',1,'history fixture')", record, run, target, service, env, host)
	list := func(filter string) []object {
		var out struct{ Data []object }
		if err := json.Unmarshal(call("GET", "deployments?recordId="+record+filter, nil, 200).Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Data
	}
	if rows := list("&commit=ABC"); len(rows) != 1 || rows[0]["isCurrent"] != true || rows[0]["rollbackAvailable"] != false || rows[0]["serverHost"] != "historical.test" {
		t.Fatal(rows)
	}
	if rows := list("&commit=abc&repositoryId=" + uuid.NewString()); len(rows) != 0 {
		t.Fatal(rows)
	}
	call("GET", "deployments?commit=not-a-sha", nil, 400)
	path := "projects/" + project + "/services/" + service + "/version-checks"
	view := data(call("GET", path+"?environmentId="+env, nil, 200))
	if at(view, "latest", "id") != report || len(items(view["reports"])) != 1 || len(items(view["targets"])) != 1 || at(items(view["targets"])[0], "serverId") != host {
		t.Fatal(view)
	}
	group := uuid.NewString()
	put("update environments set default_target_selection_json=? where id=?", encode(object{"groupIds": []string{group}, "serverIds": []string{}}), env)
	if v := data(call("GET", path+"?environmentId="+env, nil, 200)); len(items(v["targets"])) != 0 {
		t.Fatal(v)
	}
	put("update environments set default_target_selection_json=null where id=?", env)
	call("GET", path+"?environmentId="+uuid.NewString(), nil, 404)
	put("delete from deployment_records where id=?", record)
	put("delete from pipeline_runs where id=?", run)
	put("delete from task_targets where id=?", target)
	put("delete from tasks where id=?", task)
	put("delete from pipeline_versions where id=?", ver)
	put("delete from pipelines where id=?", pipe)
}
