package control

import (
	"net/http/httptest"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/google/uuid"
)

func TestDeliveryFlowCatalog(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		db, err := store.Open(t.Context(), driver, loc, false)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		project := uuid.NewString()
		q := &request{api: New(db, false), Request: httptest.NewRequestWithContext(t.Context(), "GET", "/delivery-flows?projectIds="+project+","+project, nil)}
		put := func(sql string, args ...any) {
			t.Helper()
			if _, err := q.exec(sql, args...); err != nil {
				t.Fatal(err)
			}
		}
		list := func() []object {
			t.Helper()
			result, err := q.deliveryFlowCatalog()
			if err != nil {
				t.Fatal(err)
			}
			return result.([]object)
		}
		put("insert into users(id,username,password_hash,created_at,updated_at) values('u','op','x',0,0)")
		put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'catalog','catalog','u',0,0)", project)
		put("insert into services(id,project_id,name,slug,created_at,updated_at) values('svc',?,'web','web',0,0)", project)
		draft := `{"canvas":{"model":"FLOW_V2","nodes":[{"id":"draft","type":"START","name":"Draft"},{"id":"build","type":"START","name":"Build draft"}]}}`
		published := `{"canvas":{"model":"FLOW_V2"},"flows":[{"id":"build","model":"FLOW_V2","name":"Build release","nodes":[{"id":"start","type":"START","start":{"artifacts":[],"release":{"serviceId":"svc"}}},{"id":"checkout","type":"CHECKOUT"},{"id":"b","type":"BUILD"},{"id":"end","type":"END"}],"edges":[{"from":"b","to":"end"}]},{"id":"published","model":"FLOW_V2","name":"Published only","nodes":[{"type":"DEPLOY_ARTIFACT"}]}]}`
		put("insert into execution_graphs(id,project_id,revision,published_version,draft_json,created_at,updated_at) values('g',?,2,1,?,0,0)", project, draft)
		put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values('v','g',1,1,?,0,'u')", published)
		for _, id := range []string{"run1", "run2", "removed"} {
			put(`insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at) values(?,?,'g',1,'build','build','u',?,'h','h','{}','SUCCESS',5)`, id, project, id)
		}
		put("update execution_flow_runs set deleted_at=6,created_at=6 where id='removed'")
		put(`insert into execution_graph_triggers(id,project_id,flow_id,version,name,kind,config_json,enabled,created_by,created_at,updated_at)
   values('t',?,'build',1,'poll','CRON','{"cronMode":"POLL"}',1,'u',0,0)`, project)
		rows := list()
		if len(rows) != 1 || rows[0]["projectId"] != project || rows[0]["hasDraftChanges"] != true {
			t.Fatal(rows)
		}
		flows := rows[0]["flows"].([]object)
		if len(flows) != 3 || flows[0]["id"] != "draft" || flows[0]["version"] != nil || flows[2]["inDraft"] != false {
			t.Fatal(flows)
		}
		build := flows[1]
		if build["name"] != "Build release" || build["inDraft"] != true || build["serviceName"] != "web" || build["needsWorkspaceInput"] != true || build["hasRuntimeInputs"] != true || encode(build["triggerKinds"]) != `["POLL"]` || at(build, "latestRun", "id") != "run2" {
			t.Fatal(build)
		}
		put("update execution_graphs set revision=1 where id='g'")
		put("update services set archived_at=1 where id='svc'")
		rows = list()
		build = rows[0]["flows"].([]object)[1]
		if build["serviceId"] != nil || build["hasDraftChanges"] != false || rows[0]["hasDraftChanges"] != false {
			t.Fatal(rows)
		}
		put("update execution_graph_versions set retired_at=1 where id='v'")
		flows = list()[0]["flows"].([]object)
		if len(flows) != 2 || flows[1]["version"] != nil || flows[1]["name"] != "Build draft" {
			t.Fatal(flows)
		}
		q.URL.RawQuery = "projectId=" + uuid.NewString()
		if rows := list(); len(rows) != 0 {
			t.Fatal(rows)
		}
		q.URL.RawQuery = "projectIds=broken"
		if _, err := q.deliveryFlowCatalog(); err == nil || err.(*problem).status != 400 {
			t.Fatal("invalid project filter", err)
		}
	})
}
