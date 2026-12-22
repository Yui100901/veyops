package control

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// A busy, unsubscribed entry must not fill the worker's page or prevent
// retirement while another entry in the same project has a subscriber.
func TestFlowNoticeWindows(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		run := func(flow string, stamp int64) string {
			t.Helper()
			id := uuid.NewString()
			f.put(t, `insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,finished_at,execution_server_id)
                values(?,?,?,1,?,'demo','u',?,'h','h','{}','FAILED',0,?,?)`, id, f.project, f.project, flow, id, stamp, f.server)
			return id
		}
		save := func(user string, subs ...flowSubscription) {
			t.Helper()
			f.put(t, `insert into system_settings(key,value_json,updated_at) values(?,?,0) on conflict(key) do update set value_json=excluded.value_json`, flowSubscriptionPrefix+user, encode(subs))
		}
		check := func(want ...string) {
			t.Helper()
			pending, err := f.q.pendingFlowResults()
			if err != nil {
				t.Fatal(err)
			}
			if len(pending) != len(want) {
				t.Fatalf("pending groups = %d, want %d", len(pending), len(want))
			}
			protected := map[string]bool{}
			for i, id := range want {
				if pending[i]["batch"] != id {
					t.Fatalf("unexpected group at %d: %v", i, pending[i])
				}
				protected["run/"+id] = true
			}
			groups, err := f.q.historyRetentionGroups(200)
			if err != nil {
				t.Fatal(err)
			}
			for key, group := range groups {
				if (group.HistoryReason == "站内通知待汇总") != protected[key] {
					t.Fatalf("history %s: %q, want pending = %v", key, group.HistoryReason, protected[key])
				}
			}
		}
		for i := range 25 {
			run("second", int64(10+i))
		}
		earlier := run("start", 40)
		later := run("start", 50)
		sibling := run("second", 60)
		check()
		save("u", flowSubscription{Project: f.project, Flow: "start", Mode: "ALL", Since: 10})
		check(earlier, later)
		// The user's more recent entry-specific choice overrides their
		// project default, but must never override someone else's choice.
		save("u", flowSubscription{Project: f.project, Mode: "ALL", Since: 35}, flowSubscription{Project: f.project, Flow: "start", Mode: "RECOVERY", Since: 50})
		check(later, sibling)
		f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at) values('v','reader','x','ADMIN',0,0)")
		save("v", flowSubscription{Project: f.project, Mode: "ALL", Since: 40})
		check(earlier, later, sibling)
		f.put(t, "update users set status='DISABLED' where id='v'")
		check(later, sibling)

		// A batch that finishes on the subscription boundary includes its
		// earlier targets, even if the subscriber joined after they finished.
		batch := uuid.NewString()
		f.put(t, "insert into release_batches(id,project_id,inputs_json,created_at) values(?,?,'{}',0)", batch, f.project)
		f.put(t, "insert into release_batch_members(run_id,batch_id,server_id,attempt) values(?,?,?,1),(?,?,?,1)", earlier, batch, f.server, later, batch, uuid.NewString())
		check(batch, sibling)
		pending, err := f.q.pendingFlowResults()
		var ids []string
		if err != nil || len(pending) != 2 || json.Unmarshal([]byte(field(pending[0], "ids")), &ids) != nil || len(ids) != 2 || !slices.Contains(ids, earlier) || !slices.Contains(ids, later) {
			t.Fatalf("batch split by subscription time: %v, %v", pending, err)
		}
	})
}
