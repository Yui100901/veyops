package graphadvance

import (
	"testing"
)

func TestEntryDeadline(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			f := newFixture(t, driver)
			f.exec("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_by,created_at) values('v','g',1,1,$1,'u',0)", examples)
			f.run("first", "approval", 1, "s", nil)
			f.run("waiting", "route", 2, "s", nil)
			f.exec(`update execution_flow_runs set inputs_json='{"inputs":{"value":"release"},"simplified":{"scheduling":{"mode":"PARALLEL","timeoutSeconds":2}}}'`)
			f.start("first")
			f.now += 2000
			f.start("waiting")
			f.status("waiting", "QUEUED")
			f.decide("first", "u", "APPROVE", "", 409)
			f.status("first", "TIMED_OUT")
			f.node("first-gate", "TIMED_OUT")
			f.start("waiting")
			f.status("waiting", "WAITING")
			f.now += 1500
			f.start("waiting")
			f.node("waiting-delay", "SUCCESS")
			f.node("waiting-parallel", "WAITING")
			f.r = New(f.db)
			f.r.now = func() int64 { return f.now }
			f.now += 500
			f.start("waiting")
			f.start("waiting")
			f.status("waiting", "TIMED_OUT")
			f.node("waiting-parallel", "TIMED_OUT")
			f.node("waiting-end", "SKIPPED")
			f.check("select count(*) from audit_logs where action='execution-flow.timeout'", "2")
			f.run("manual", "route", 3, "s", nil)
			f.exec(`update execution_flow_runs set inputs_json='{"inputs":{"value":"release"},"simplified":{"scheduling":{"mode":"PARALLEL","timeoutSeconds":1}}}' where id='manual'`)
			f.start("manual")
			f.exec("update execution_flow_runs set status='CANCEL_REQUESTED' where id='manual'")
			f.now += 1100
			f.start("manual")
			f.status("manual", "CANCELLED")
			f.check("select count(*) from audit_logs where action='execution-flow.timeout'", "2")
		})
	}
}
