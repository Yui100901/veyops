package control

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestGraphRunHistoryAndBatch(t *testing.T) {
	db, err := store.Open(t.Context(), "sqlite", filepath.Join(t.TempDir(), "runs.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	project, other, batch := uuid.NewString(), uuid.NewString(), uuid.NewString()
	earlier, later := "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	routes := chi.NewRouteContext()
	routes.URLParams.Add("project", project)
	routes.URLParams.Add("batch", batch)
	ctx := context.WithValue(t.Context(), chi.RouteCtxKey, routes)
	q := &request{api: New(db, false), Request: httptest.NewRequestWithContext(ctx, "GET", "/", nil)}
	put := func(stmt string, args ...any) {
		t.Helper()
		if _, err := q.exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	put("insert into users(id,username,password_hash,created_at,updated_at) values('u','op','x',0,0)")
	for _, id := range []string{project, other} {
		put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,?,?,'u',0,0)", id, id, id)
	}
	put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g',?,1,'{}',0,0)", project)
	put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values('v','g',1,1,'{}',0,'u')")
	put("insert into release_batches(id,project_id,inputs_json,created_at) values(?,?,'{}',0)", batch, project)
	snapshot := `{"simplified":{"workspaceSource":{"artifactId":"ws","runId":"origin","sources":[{"commitSha":"sha1"}]},"artifactInputs":[{"artifactId":"img","name":"web","sourceRunId":"origin"}]},"private":"secret"}`
	for i, id := range []string{earlier, later} {
		put(`insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at)
			values(?,?,'g',1,'f','release','u',?,'h','h',?,'SUCCESS',10)`, id, project, id, snapshot)
		put("insert into release_batch_members(run_id,batch_id,server_id,attempt) values(?,?,'host',?)", id, batch, i+1)
	}
	history, err := q.graphRunHistory()
	if err != nil {
		t.Fatal(err)
	}
	rows := history.([]object)
	if len(rows) != 2 || rows[0]["id"] != later || rows[0]["triggerType"] != "MANUAL" {
		t.Fatal(rows)
	}
	result, err := q.graphReleaseBatch()
	if err != nil {
		t.Fatal(err)
	}
	members := result.(object)["members"].([]object)
	if len(members) != 2 || members[0]["id"] != earlier || members[0]["inputs_json"] != nil || encode(members[0]["commits"]) != `["sha1"]` || len(members[0]["inputs"].([]object)) != 2 {
		t.Fatal(members)
	}
	put("update execution_flow_runs set deleted_at=12 where id=?", later)
	q.URL.RawQuery = "before=" + later
	history, err = q.graphRunHistory()
	if err != nil || len(history.([]object)) != 1 || history.([]object)[0]["id"] != earlier {
		t.Fatal(history, err)
	}
	routes.URLParams.Add("project", other)
	if _, err := q.graphReleaseBatch(); err == nil || err.(*problem).status != 404 {
		t.Fatal("foreign batch", err)
	}
	if _, err := q.graphRunHistory(); err == nil || err.(*problem).status != 404 {
		t.Fatal("foreign cursor", err)
	}
}
