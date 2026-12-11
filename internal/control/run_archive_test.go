package control

import (
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/tasklog"
	"github.com/google/uuid"
)

func testRunArchive(t *testing.T, q *request, user string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := q.exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	project := uuid.NewString()
	exec("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'archive','archive',?,0,0)", project, user)
	exec("insert into execution_graphs(id,project_id,revision,draft_json,published_version,created_at,updated_at) values(?,?,2,'{}',2,0,0)", project, project)
	credential, registry := uuid.NewString(), uuid.NewString()
	exec("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'retired-path','TOKEN','test','test','test',?,0,0)", credential, user)
	exec("insert into registries(id,name,registry_url,credential_id,created_at) values(?,'frozen registry','archive.test',?,0)", registry, credential)
	def := object{"flows": []object{{"model": "FLOW_V2", "id": "f", "name": "release", "nodes": []object{{"id": "end", "name": "end", "finish": object{"images": []object{{"registryId": registry}}}}}}}}
	old, rule := uuid.NewString(), uuid.NewString()
	for i, id := range []string{old, uuid.NewString()} {
		exec("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,?,?,?,0,?)", id, project, i+1, i+1, encode(def), user)
	}
	base := "projects/" + project + "/execution-graph/"
	testGraphTriggerSettings(t, q, project, user, call, data)
	call("POST", base+"versions/2/retire", nil, 409)
	exec("insert into execution_graph_triggers(id,project_id,flow_id,version,name,kind,config_json,enabled,created_by,created_at,updated_at) values(?,?,'f',1,'trigger','API','{}',1,?,0,0)", rule, project, user)
	call("POST", base+"versions/1/retire", nil, 409)
	exec("update execution_graph_triggers set enabled=0 where id=?", rule)
	exec("insert into execution_graph_trigger_events(id,trigger_id,event_key,request_hash,status,graph_version,created_at) values(?,?,'key','hash','PENDING',1,0)", uuid.NewString(), rule)
	call("POST", base+"versions/1/retire", nil, 409)
	exec("delete from execution_graph_trigger_events where trigger_id=?", rule)
	stamp := data(call("POST", base+"versions/1/retire", nil, 201))["retiredAt"]
	if stamp == nil || data(call("POST", base+"versions/1/retire", nil, 201))["retiredAt"] != stamp {
		t.Fatal("retirement not idempotent")
	}
	var paths string
	if err := q.row("select credential_paths_json from execution_graph_versions where id=?", old).Scan(&paths); err != nil || !strings.Contains(paths, credential) || !strings.Contains(paths, "frozen registry") {
		t.Fatal(paths, err)
	}
	exec("delete from registries where id=?", registry)
	exec("delete from credentials where id=?", credential)
	root, child, task, snapshot := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{task, snapshot} {
		exec("insert into tasks(id,name,task_type,status,created_by,payload_json,created_at,updated_at) values(?,'archive','COMMAND','SUCCESS',?,'{}',0,0)", id, user)
	}
	for _, r := range []struct {
		id     string
		parent any
	}{{root, nil}, {child, root}} {
		exec("insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,parent_run_id) values(?,?,?,1,'f','release',?,?,'h','h','{}','SUCCESS',0,?)", r.id, project, project, user, r.id, r.parent)
	}
	exec("insert into execution_node_runs(id,run_id,node_id,name,node_type,position,status,log,task_id,evidence_json) values(?,?,'work','work','SHELL',1,'RUNNING','password=hidden',?,?)", uuid.NewString(), child, task, encode(object{"snapshotTaskId": snapshot}))
	exec("insert into execution_node_runs(id,run_id,node_id,name,node_type,position,status,log) values(?,?,'start','start','START',0,'SUCCESS','已完成')", uuid.NewString(), root)
	key := "logs/1970/01/" + task + ".log"
	exec("update tasks set log_file_key=? where id=?", key, task)
	if _, err := tasklog.Append(dir, key, "", []byte("你好日志")); err != nil {
		t.Fatal(err)
	}
	runPath := base + "runs/"
	node := data(call("GET", runPath+root+"/nodes/start/logs", nil, 200))
	if node["source"] != "NODE" || node["nextOffset"] != float64(len("已完成")) {
		t.Fatal(node)
	}
	logPath := runPath + child + "/nodes/work/logs"
	row := data(call("GET", logPath+"?offset=6", nil, 200))
	if row["source"] != "TASK" || row["content"] != "日志" || row["summary"] != "password=[REDACTED]" || row["status"] != "SUCCESS" {
		t.Fatal(row)
	}
	call("GET", logPath+"?offset=-1", nil, 400)
	call("DELETE", "tasks/"+task, nil, 409)
	call("DELETE", runPath+child, nil, 409)
	exec("update tasks set lease_owner='fixture' where id=?", snapshot)
	call("DELETE", runPath+root, nil, 409)
	call("GET", logPath, nil, 200)
	exec("update tasks set lease_owner=null where id=?", snapshot)
	call("DELETE", runPath+root, nil, 200)
	call("GET", logPath, nil, 404)
	call("DELETE", runPath+root, nil, 404)
	for _, id := range []string{task, snapshot} {
		call("GET", "tasks/"+id, nil, 404)
	}
	if _, err := os.Stat(filepath.Join(dir, key)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("archived log", err)
	}
	task = uuid.NewString()
	exec("insert into tasks(id,name,task_type,status,created_by,payload_json,created_at,updated_at) values(?,'archive','COMMAND','RUNNING',?,'{}',0,0)", task, user)
	call("DELETE", "tasks/"+task, nil, 409)
	exec("update tasks set status='FAILED' where id=?", task)
	call("DELETE", "tasks/"+task, nil, 200)
}
