package control

import (
	"fmt"
	"github.com/Yui100901/veyops/internal/artifactretention"
	"github.com/Yui100901/veyops/internal/store"
	"testing"
)

func TestPhysicalRetention(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		ctx := t.Context()
		db, err := store.Open(ctx, driver, location, false)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err = db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		put := func(s string, args ...any) {
			t.Helper()
			if _, err := db.ExecContext(ctx, db.Bind(s, "id", "value"), args...); err != nil {
				t.Fatal(err)
			}
		}
		put("insert into users(id,username,password_hash,created_at,updated_at) values('u','op','x',0,0)")
		put("insert into projects(id,name,slug,created_by,created_at,updated_at) values('p','pr','pr','u',0,0)")
		put("insert into services(id,project_id,name,slug,created_at,updated_at) values('s','p','svc','svc',0,0)")
		put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g','p',1,'{}',0,0)")
		put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values('v','g',1,1,'{}',0,'u')")
		put(`insert into system_settings(key,value_json,updated_at) values('artifacts:retention:service:s','{"maxDays":30,"maxBuilds":1}',0)`)
		for _, v := range []struct {
			id, status string
			at         int
		}{{"old", "SUCCESS", 1}, {"new", "SUCCESS", 2}, {"active", "RUNNING", 0}} {
			put(`insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at) values(@id,'p','g',1,'f','release','u',@id,'h','h','{}',@value,0)`, v.id, v.status)
			put(`insert into artifacts(id,graph_run_id,project_id,service_id,artifact_type,storage_type,storage_key,physical_json,created_at) values(@id,@id,'p','s','FILE','LOCAL_FILE','shared','{}',@value)`, v.id, v.at)
		}
		// Two instances of the same successful run count once; the pinned instance is retained.
		put(`insert into artifacts(id,graph_run_id,project_id,service_id,artifact_type,storage_type,storage_key,physical_json,created_at,pinned_at) values('pin','old','p','s','FILE','LOCAL_FILE','shared','{}',1,10)`)
		input := artifactretention.Request{Now: 1000, Persistent: true}
		result, err := artifactretention.Select(ctx, db, input)
		if err != nil || len(result.Refs) != 1 || result.Refs[0].InstanceID != "old" {
			t.Fatalf("ranked candidates: %+v, %v", result, err)
		}
		for n := 0; n < 53; n++ {
			put(`insert into artifacts(id,temporary_root_id,project_id,service_id,artifact_type,storage_type,storage_key,created_at) values(@id,'old','p','s','FILE','LOCAL_FILE','temporary',0)`, fmt.Sprintf("temp-%02d", n))
		}
		input.Persistent = false
		first, err := artifactretention.Select(ctx, db, input)
		if err != nil || len(first.Refs) != 50 || first.After == nil {
			t.Fatal(first, err)
		}
		input.After = first.After
		last, err := artifactretention.Select(ctx, db, input)
		if err != nil || len(last.Refs) != 3 || last.Refs[0].InstanceID != "temp-50" || last.After != nil {
			t.Fatal(last, err)
		}
	})
}
