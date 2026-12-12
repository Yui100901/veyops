package control

import (
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
)

func TestTaskCenterPagesTasksAndFlows(t *testing.T) {
	db, err := store.Open(t.Context(), "sqlite", filepath.Join(t.TempDir(), "center.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	q := &request{api: New(db, false), Request: httptest.NewRequest("GET", "/", nil)}
	for _, stmt := range []string{
		`insert into users(id,username,password_hash,created_at,updated_at) values('u','operator','x',0,0)`,
		`insert into projects(id,name,slug,created_by,created_at,updated_at) values('p','site','site','u',0,0)`,
		`insert into tasks(id,name,task_type,status,created_by,payload_json,created_at,updated_at) values
			('same','50%_命令','COMMAND','RUNNING','u','{"interactive":true}',10,10),
			('node-task','内部任务','COMMAND','SUCCESS','u','{}',15,15)`,
		`insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('p','p',1,'{}',0,0)`,
		`insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values('v','p',1,1,'{}',0,'u')`,
		`insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,task_id)
			values('same','p','p',1,'entry','50%_发布','u','k','a','b','{}','SUCCESS',10,'node-task')`,
	} {
		if _, err := q.exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	page := func(params url.Values) object {
		t.Helper()
		q.URL.RawQuery = params.Encode()
		got, err := taskCenter(q)
		if err != nil {
			t.Fatal(err)
		}
		return got.(object)
	}
	first := page(url.Values{"limit": {"1"}})
	row := first["items"].([]object)[0]
	if row["type"] != "EXECUTION_FLOW" || row["projectName"] != "site" {
		t.Fatal(row)
	}
	next := page(url.Values{"limit": {"1"}, "before": {first["nextBefore"].(string)}})
	rows := next["items"].([]object)
	if len(rows) != 1 || rows[0]["interactive"] != true || next["nextBefore"] != nil {
		t.Fatal(next)
	}
	filtered := page(url.Values{"status": {"ACTIVE"}, "q": {"%_"}})
	if rows := filtered["items"].([]object); len(rows) != 1 || rows[0]["type"] != "COMMAND" {
		t.Fatal(filtered)
	}
}
