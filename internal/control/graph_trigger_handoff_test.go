package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestLegacyTriggerHandoff(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		api := f.q.api
		id, cron, event := uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, `insert into execution_graph_triggers(id,project_id,flow_id,version,name,kind,config_json,enabled,created_by,created_at,updated_at,next_at) values
          (?,?,'start',1,'api','API','{"revision":"old","private":"PRIVATE"}',1,'u',0,0,null),
          (?,?,'start',1,'cron','CRON','{"revision":"old","cron":"* * * * *","timeZone":"Asia/Shanghai"}',1,'u',0,0,1)`, id, f.project, cron, f.project)
		f.put(t, `insert into execution_graph_trigger_events(id,trigger_id,event_key,request_hash,status,input_value,created_at) values(?,?,'old-event','x','PENDING','{"raw":"PRIVATE"}',1)`, event, id)
		check := func(offline bool, want ...string) {
			t.Helper()
			err := api.CheckTriggerHandoff(t.Context(), offline)
			if len(want) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			for _, s := range want {
				if err == nil || !strings.Contains(err.Error(), s) || strings.Contains(err.Error(), "PRIVATE") {
					t.Fatal(s, err)
				}
			}
		}
		check(true, event, id, cron)
		check(false, event)
		// A deleted project's rules cannot be paused from the UI. Its unfinished
		// events still need reconciliation, even when no rules can be dispatched.
		f.put(t, "update projects set deleted_at=1 where id=?", f.project)
		if err := api.CheckTriggerHandoff(t.Context(), true); err == nil || !strings.Contains(err.Error(), event) || strings.Contains(err.Error(), cron) || strings.Contains(err.Error(), id) {
			t.Fatal("only the pending event should block handoff", err)
		}
		f.count(t, "execution_graph_trigger_events where status='PENDING'", 1)
		f.put(t, "update execution_graph_trigger_events set status='REJECTED',finished_at=2 where id=?", event)
		check(true)
		f.put(t, "update projects set deleted_at=null where id=?", f.project)
		check(false)
		check(true, id, cron)
		list := f.call(t, "GET", f.base, nil, nil)
		if list.Code != 200 || strings.Count(list.Body.String(), `"requiresAuthorization":true`) != 2 || strings.Contains(list.Body.String(), "PRIVATE") {
			t.Fatal(list.Body.String())
		}
		if err := api.GraphTriggerSweep()(t.Context(), now()); err != nil {
			t.Fatal(err)
		}
		f.count(t, "execution_graph_triggers where next_at=1", 1)
		f.post(t, "/"+id+"/invoke", object{"eventId": "retry"}, 409)
		f.count(t, "execution_graph_trigger_events", 1)
		f.count(t, "execution_flow_runs", 0)
		r, err := f.q.loadRule(id)
		if err != nil {
			t.Fatal(err)
		}
		if err = f.q.validateTriggerFollow(r, f.def, 2, false); err == nil || approvedTrigger(r.cfg) {
			t.Fatal("automatic follow approved an old rule")
		}
		update := func(id string, b object) {
			ruleResponse(t, f.call(t, "PATCH", f.base+"/"+id, b, nil), 200)
		}
		update(cron, object{"kind": "CRON", "name": "cron", "flowId": "start", "cron": "* * * * *", "enabled": false})
		b := object{"kind": "API", "name": "api", "flowId": "start", "version": 1, "enabled": true, "triggerId": id}
		if result := f.post(t, "/preflight", b, 200); result["eligible"] != true {
			t.Fatal(result)
		}
		check(true, id)
		delete(b, "triggerId")
		f.put(t, "update users set role='OPERATOR' where id='u'")
		ruleResponse(t, f.call(t, "PATCH", f.base+"/"+id, b, nil), 403)
		f.put(t, "update users set role='ADMIN' where id='u'")
		update(id, b)
		check(true)
		if out := f.post(t, "/"+id+"/invoke", object{"eventId": "retry"}, 202); out["status"] != "QUEUED" {
			t.Fatal(out)
		}
		f.count(t, "execution_flow_runs", 1)
		f.count(t, "execution_graph_trigger_events where id=? and status='REJECTED'", 1, event)
		// Pre-migration events may have no flow_id. A replay of the same
		// rule must retain its history, but a foreign rule must not borrow it.
		for _, rule := range []string{id, cron} {
			f.put(t, `insert into execution_graph_trigger_events(id,trigger_id,event_key,request_hash,status,duplicate_of,created_at)
				values(?,?,'replay','hash','DUPLICATE',?,3)`, uuid.NewString(), rule, event)
			history := f.call(t, "GET", f.base+"/"+rule+"/events", nil, nil)
			want := rule == id
			if history.Code != 200 || strings.Contains(history.Body.String(), `"duplicateOf":"`+event+`"`) != want {
				t.Fatalf("legacy duplicate linkage, rule %s: %d", rule, history.Code)
			}
			replayed, err := f.q.priorGraphEvent(&graphRule{id: rule, project: f.project}, "replay", "hash")
			if err != nil || (field(replayed, "duplicateOf") == event) != want {
				t.Fatal("legacy duplicate replay", rule, err)
			}
		}
		// Previously approved timers must not occupy a scheduler slot after deletion.
		f.put(t, "update execution_graph_triggers set kind='CRON',next_at=1 where id=?", id)
		f.put(t, "update projects set deleted_at=2 where id=?", f.project)
		if err := api.GraphTriggerSweep()(t.Context(), now()); err != nil {
			t.Fatal(err)
		}
		f.count(t, "execution_graph_triggers where enabled=1 and next_at=1", 1)
		f.count(t, "execution_flow_runs", 1)
	})
}
