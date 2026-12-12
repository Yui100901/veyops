package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestGraphRunDetail(t *testing.T) {
	controlDatabases(t, testGraphRunDetail)
}

func testGraphRunDetail(t *testing.T, driver, location string) {
	db, err := store.Open(t.Context(), driver, location, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	api := New(db, false)
	router := chi.NewRouter()
	api.Register(router, map[string]bool{"execution-graphs": true}, "fixture")
	q := &request{api: api, Request: httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)}
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	project, run := uuid.NewString(), uuid.NewString()
	token := strings.Repeat("c", 64)
	get := func(p, id string, status int) object {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), "GET", prefix+"projects/"+p+"/execution-graph/runs/"+id, nil)
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("GET %s returned %d, expected %d: %s", req.URL.Path, w.Code, status, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "not-for-client") {
			t.Fatal("exposed a private run or task field")
		}
		var out struct{ Data object }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Data
	}
	get(project, run, 401)
	put("insert into users(id,username,password_hash,role,created_at,updated_at) values('u','viewer','x','VIEWER',0,0)")
	put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,0)", tokenHash(token), now()+600000)
	get("bad", run, 400)
	get(project, "bad", 400)
	get(project, run, 404)
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'p','p','u',0,0)", project)
	put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g',?,2,'{}',0,0)", project)
	def := `{"flows":[{"id":"f","name":"frozen","nodes":[
		{"id":"start","type":"START","inputs":[{"id":"cred","type":"CREDENTIAL"},{"id":"vars","type":"VARIABLES"},{"id":"text","type":"TEXT"}]},
		{"id":"shell","type":"SHELL"},{"id":"roll","type":"ROLLBACK_ARTIFACT","name":"rollback"},{"id":"end","type":"END"}
	]},{"id":"not-for-client","nodes":[]}]}`
	put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by,retired_at) values('v','g',1,1,?,0,'u',9)", def)
	snapshot := `{"inputs":{"parameters":{"text":"branch","cred":"not-for-client","vars":{"raw":"not-for-client"},"unknown":"not-for-client"}},
		"frozenEnvironment":{"secretVariables":{"key":"not-for-client"}},
		"simplified":{"placement":{"location":"MANAGER"},"sources":[],"finish":{"workspaceRetention":{"days":5},"images":[{"source":"REGISTRY"}]},
			"release":{"artifactId":"fixed","path":"web","profile":{"artifactDefinitionId":"def","hash":"not-for-client"}}}}`
	put(`insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,workspace_path)
		values(?,?,'g',1,'f','entry','u','key','h','h',?,'RUNNING',1,'/work')`, run, project, snapshot)
	get(project, run, 404) // A run without nodes is not a published run detail.
	put(`insert into tasks(id,task_type,created_by,payload_json,created_at,updated_at)
		values('task','COMMAND','u','{"graphModule":{"variableSources":[{"key":"ENV","source":"NODE","isSecret":true,"value":"not-for-client"}]}}',1,1)`)
	put(`insert into task_targets(id,task_id,server_name_snapshot,host_snapshot,error_summary)
		values('t2','task','b','not-for-client','secret=not-for-client'),('t1','task','a','not-for-client',null)`)
	put(`insert into audit_logs(id,actor_type,action,resource_type,resource_id,details_json,created_at)
		values('a','SYSTEM','execution-flow.release.inspected','execution-release-target','t1','{"inspection":{"status":"not-for-client"}}',1)`)
	put(`insert into execution_node_runs(id,run_id,node_id,name,node_type,position,status,log,task_id,dispatch_json,output_json)
		values('end',?,'end','end','END',4,'PENDING','',null,null,'{"result":"ok"}'),
		('roll',?,'roll','rollback','ROLLBACK_ARTIFACT',3,'SKIPPED','',null,'{"flowId":"f","nodeId":"roll","artifactIds":["used","fixed","used"],"pipelineId":"p","pipelineHash":"not-for-client","configuration":{"variables":[{"key":"VEYOPS_X","source":"PROJECT","sensitive":false}]}}',null),
		('shell',?,'shell','shell','SHELL',2,'PENDING','password=not-for-client','task','{"type":"SHELL","variableSources":[{"key":"not-for-client"}]}',null),
		('start',?,'start','start','START',1,'SUCCESS','',null,null,null)`, run, run, run, run)
	get(uuid.NewString(), run, 404)
	detail := get(project, run, 200)
	if detail["triggerType"] != "MANUAL" || at(detail, "trigger", "triggeredAt") != float64(1) || at(detail, "definition", "name") != "frozen" || detail["flowName"] != "entry" || encode(detail["outputs"]) != "{}" {
		t.Fatal(detail)
	}
	if encode(at(detail, "inputs", "parameters")) != `{"cred":"[REDACTED]","text":"branch"}` || encode(detail["artifactIds"]) != `["used","fixed"]` {
		t.Fatal(detail)
	}
	nodes := items(detail["nodes"])
	if len(nodes) != 4 || at(nodes[0], "nodeId") != "start" || at(nodes[1], "status") != "QUEUED" || at(nodes[1], "logSource") != "TASK" || at(nodes[1], "log") != "password=[REDACTED]" || encode(at(nodes[2], "variableSources")) != "[]" {
		t.Fatal(nodes)
	}
	targets := items(at(nodes[1], "targets"))
	if len(targets) != 2 || at(targets[0], "serverName") != "a" || at(targets[1], "errorSummary") != "secret=[REDACTED]" {
		t.Fatal(targets)
	}
	if at(detail, "simplified", "workspaceSource", "kind") != "NEW" || at(detail, "simplified", "workspaceState") != nil || at(detail, "simplified", "imageTag") != nil || at(detail, "simplified", "release", "contentPath") != "web" {
		t.Fatal(detail["simplified"])
	}
	put("update tasks set status='PENDING',available_at=9007199254740991 where id='task'")
	if at(items(get(project, run, 200)["nodes"])[1], "status") != "WAITING" {
		t.Fatal("approval wait not visible")
	}
	if log := get(project, run+"/nodes/shell/logs", 200); log["status"] != "WAITING" || log["summary"] != "password=[REDACTED]" {
		t.Fatal("node log and run detail disagree", log)
	}
	put("update execution_node_runs set status='SUCCESS' where id in ('shell','end')")
	put("update execution_flow_runs set status='SUCCESS',finished_at=5 where id=?", run)
	detail = get(project, run, 200)
	if at(detail, "outputs", "result") != "ok" || at(detail, "simplified", "workspaceState") != "RETAINED" || at(items(detail["nodes"])[1], "status") != "SUCCESS" {
		t.Fatal(detail)
	}
	put("update execution_flow_runs set workspace_cleanup_after=8 where id=?", run)
	if at(get(project, run, 200), "simplified", "workspaceState") != "PENDING_CLEANUP" {
		t.Fatal("cleanup state not visible")
	}
	// Merge delivery references, pipeline outputs and workspace snapshots in
	// that order. An artifact linked through both producers appears once.
	put("insert into services(id,project_id,name,slug,created_at,updated_at) values('svc',?,'svc','svc',0,0)", project)
	put("insert into environments(id,project_id,name,slug,created_at,updated_at) values('env',?,'env','env',0,0)", project)
	put("insert into pipelines(id,project_id,service_id,name,created_at,updated_at) values('p',?,'svc','build',0,0)", project)
	put("insert into pipeline_versions(id,pipeline_id,version,definition_json,created_by,created_at) values('version','p',1,'{}','u',0)")
	put("insert into pipeline_runs(id,task_id,pipeline_id,pipeline_version_id,project_id,service_id,environment_id,git_ref,commit_sha,build_location_snapshot,artifact_type_snapshot,created_at) values('build','task','p','version',?,'svc','env','main','sha','MANAGER','FILE',1)", project)
	put(`insert into artifacts(id,project_id,service_id,pipeline_run_id,graph_run_id,artifact_type,storage_type,storage_key,artifact_name,created_at)
		values('z',?,'svc','build',null,'FILE','LOCAL_FILE','not-for-client','other',1),
		('b',?,'svc','build',?,'FILE','LOCAL_FILE','not-for-client','file',1),
		('a',?,'svc',null,?,'DOCKER_IMAGE','REMOTE_IMAGE','web:v1','image',1)`, project, project, run, project, run)
	detail = get(project, run, 200)
	snapshots := items(at(detail, "simplified", "artifacts"))
	if encode(detail["artifactIds"]) != `["used","fixed","b","z","a"]` || len(snapshots) != 2 || at(snapshots[0], "id") != "b" || at(snapshots[1], "imageReference") != "web:v1" {
		t.Fatal(detail)
	}
	put("update execution_flow_runs set deleted_at=9 where id=?", run)
	get(project, run, 404)
	put("update auth_sessions set revoked_at=9")
	get(project, run, 401)
}
