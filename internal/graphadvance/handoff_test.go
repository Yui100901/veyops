package graphadvance

import (
	"strings"
	"testing"
)

func TestGraphHandoff(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			f := newFixture(t, driver)
			f.exec(`insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_by,created_at)
    values('v','g',1,1,$1,'u',0)`, examples)
			f.run("approval", "approval", 1, "s", nil)
			f.start("approval")
			f.status("approval", "WAITING")
			f.run("other", "route", 2, "s", nil)
			if err := f.r.CheckHandoff(t.Context()); err != nil {
				t.Fatal(err)
			}
			f.status("approval", "WAITING")
			f.status("other", "QUEUED")
			f.run("legacy", "unsafe", 3, nil, nil)
			if err := f.r.CheckHandoff(t.Context()); err == nil || !strings.Contains(err.Error(), "legacy") {
				t.Fatalf("legacy flow: %v", err)
			}
			f.status("legacy", "QUEUED")
			f.exec("update execution_flow_runs set status='CANCELLED' where id='legacy'")
			if err := f.r.CheckHandoff(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
