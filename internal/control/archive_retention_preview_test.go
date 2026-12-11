package control

import (
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func testArchivePreview(t *testing.T, q *request, project, service, env string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	pipeline, version, task, run := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	put("insert into pipelines(id,project_id,service_id,name,created_at,updated_at) values(?,?,?,'archive',0,0)", pipeline, project, service)
	put("insert into pipeline_versions(id,pipeline_id,version,definition_json,created_by,created_at) select ?,?,1,'{}',created_by,0 from projects where id=?", version, pipeline, project)
	put("insert into tasks(id,task_type,status,created_by,payload_json,created_at,updated_at) select ?,'PIPELINE','SUCCESS',created_by,'{}',0,0 from projects where id=?", task, project)
	put("insert into pipeline_runs(id,task_id,pipeline_id,pipeline_version_id,project_id,service_id,environment_id,git_ref,commit_sha,build_location_snapshot,artifact_type_snapshot,created_at) values(?,?,?,?,?,?,?,'main','fixture','MANAGER','FILE',0)", run, task, pipeline, version, project, service, env)
	add := func(key string, at int) string {
		id := uuid.NewString()
		put("insert into artifacts(id,project_id,service_id,pipeline_run_id,artifact_type,storage_type,storage_key,created_at,size_bytes) values(?,?,?,?,'FILE','LOCAL_FILE',?,?,7)", id, project, service, run, key, at)
		return id
	}
	defer put("delete from pipelines where id=?", pipeline)
	defer put("delete from pipeline_versions where id=?", version)
	defer put("delete from tasks where id=?", task)
	defer put("delete from pipeline_runs where id=?", run)
	defer put("delete from artifacts where pipeline_run_id=?", run)
	archive := func() string { return uuid.NewString() + ".tar.gz" }
	key := archive()
	a, b := add(key, 2), add("C:\\old\\"+key, 1)
	preview := func() object { return data(call("GET", "artifact-retention/preview", nil, 200)) }
	got := preview()
	if got["total"] != float64(1) {
		t.Fatal(got)
	}
	first := obj(items(got["candidates"])[0])
	ids := items(first["artifactIds"])
	if len(ids) != 2 || ids[0] != a || ids[1] != b || first["sizeBytes"] != float64(7) || first["createdAt"] != float64(2) {
		t.Fatal(first)
	}
	put("update artifacts set pinned_at=1 where id=?", b)
	if got = preview(); got["total"] != float64(0) {
		t.Fatal(got)
	}
	peer := add(archive(), 3)
	put("update artifacts set image_digest='shared' where id in (?,?)", peer, b)
	if got = preview(); got["total"] != float64(0) {
		t.Fatal(got)
	}
	put("update artifacts set pinned_at=null,image_digest=null where pipeline_run_id=?", run)
	target := uuid.NewString()
	put("insert into task_targets(id,task_id,server_name_snapshot,host_snapshot) values(?,?,'fixture','fixture')", target, task)
	put("insert into deployment_records(id,pipeline_run_id,artifact_id,task_target_id,service_id,environment_id,status,health_status,compose_release_json) values(?,?,?,?,?,?,'SUCCESS','HEALTHY',?)", uuid.NewString(), run, a, target, service, env, encode(object{"images": []object{{"artifactId": peer}}}))
	if got = preview(); got["total"] != float64(0) {
		t.Fatal(got)
	}
	put("delete from deployment_records where task_target_id=?", target)
	put("delete from task_targets where id=?", target)
	// The prepared child snapshot references both archives independently of their producer.

	graph, graphVersion, consumer := uuid.NewString(), uuid.NewString(), uuid.NewString()
	createdGraph := graph
	defer put("delete from execution_graphs where id=?", createdGraph)
	put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,'{}',1,1) on conflict(project_id) do nothing", graph, project)
	if err := q.row("select id from execution_graphs where project_id=?", project).Scan(&graph); err != nil {
		t.Fatal(err)
	}
	put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) select ?,?,1001,1,'{}',1,created_by from projects where id=?", graphVersion, graph, project)
	snapshot := object{"children": object{"nested": object{"simplified": object{"workspaceSource": object{"artifactId": a}}, "plans": object{"release": object{"artifact": object{"instances": []string{peer}}}}}}}
	put("insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at) select ?,?,?,1001,'f','consumer',created_by,?,'h','h',?,'RUNNING',1 from projects where id=?", consumer, project, graph, consumer, encode(snapshot), project)
	if got = preview(); got["total"] != float64(0) {
		t.Fatal(got)
	}
	put("delete from execution_flow_runs where id=?", consumer)
	put("delete from execution_graph_versions where id=?", graphVersion)
	put("update tasks set status='NEEDS_ATTENTION' where id=?", task)
	if got = preview(); got["total"] != float64(0) {
		t.Fatal(got)
	}
	put("update tasks set status='SUCCESS' where id=?", task)
	for i := 0; i < 50; i++ {
		add(archive(), i+4)
	}
	got = preview()
	page := items(got["candidates"])
	if got["total"] != float64(52) || len(page) != 50 || obj(page[0])["createdAt"] != float64(2) || obj(page[49])["createdAt"] != float64(51) {
		t.Fatal(got)
	}
}
