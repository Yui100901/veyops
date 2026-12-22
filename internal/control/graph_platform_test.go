package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/Yui100901/veyops/internal/modules"
)

func (f *graphFixture) advance(run string) object {
	f.t.Helper()
	// A fresh runner can only use committed state, just like a worker restart.
	r := graphadvance.New(f.q.api.Database)
	r.HasModule = f.q.api.Plan.Has
	r.Resource = f.q.api.RunResource
	if e := r.Advance(f.t.Context(), run); e != nil {
		f.t.Fatal(e)
	}
	return f.request("GET", "/runs/"+run, nil, 200)
}
func graphStep(id, typ string, props ...object) object {
	n := object{"id": id, "type": typ, "name": id}
	for _, m := range props {
		for k, v := range m {
			n[k] = v
		}
	}
	return n
}
func graphEnd(start, end string) object { return object{"startId": start, "endId": end} }
func noTargetGraph() object {
	start := object{"parameters": []any{object{"key": "MODE", "kind": "TEXT", "required": true, "defaultValue": "slow"}}, "scheduling": object{"mode": "FIFO", "timeoutSeconds": 300}}
	return graphCanvas([]any{
		graphStep("go", "START", object{"start": start}),
		graphStep("mode", "CONDITION", object{"condition": object{"parameterKey": "MODE", "value": "slow"}}),
		graphStep("fork", "PARALLEL"), graphStep("log", "LOG", object{"message": "once"}), graphStep("pause", "DELAY", object{"delaySeconds": 60}), graphStep("join", "JOIN"),
		graphStep("other", "LOG", object{"message": "fast"}), graphStep("done", "END"),
		graphStep("remote", "START"), graphStep("compile", "BUILD", object{"build": object{"buildCommand": "true"}}), graphStep("built", "END"),
	}, []any{edge("go", "mode"), edge("mode", "fork", "TRUE"), edge("mode", "other", "FALSE"), edge("fork", "log"), edge("fork", "pause"), edge("log", "join"), edge("pause", "join"), edge("join", "done"), edge("other", "done"), edge("remote", "compile"), edge("compile", "built")}, []any{graphEnd("go", "done"), graphEnd("remote", "built")})
}
func TestPlatformEntry(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newGraphFixture(t, driver, location)
		f.put(t, "delete from servers")
		f.publish(noTargetGraph())
		fail := f.call(t, "POST", f.base+"/flows/remote/preview", object{"version": 2}, nil)
		if fail.Code != 400 || !strings.Contains(fail.Body.String(), "服务器") {
			t.Fatal(fail.Body.String())
		}
		var err error
		f.q.api.Plan, err = modules.Resolve("core,access,resources,projects,flows")
		if err != nil {
			t.Fatal(err)
		}
		plan := f.request("POST", "/flows/go/preview", object{"version": 2}, 201)
		if at(plan, "simplified", "location") != "PLATFORM" || at(plan, "simplified", "serverId") != nil {
			t.Fatal(plan)
		}
		first := f.run("go", "one", nil)
		id := field(first, "id")
		if first["status"] != "WAITING" || at(first, "simplified", "location") != "PLATFORM" {
			t.Fatal(first)
		}
		f.put(t, "update execution_node_runs set log='checkpoint' where run_id=? and node_id='log' and status='SUCCESS'", id)
		second := f.run("go", "two", object{"parameters": object{"input:MODE": "fast"}})
		if second["status"] != "QUEUED" {
			t.Fatal(second)
		}
		if f.advance(field(second, "id"))["status"] != "QUEUED" {
			t.Fatal("FIFO bypassed")
		}
		f.put(t, "update execution_node_runs set started_at=started_at-61000 where run_id=? and node_id='pause'", id)
		if got := f.advance(id); got["status"] != "SUCCESS" {
			t.Fatal(got)
		}
		f.count(t, "execution_node_runs where run_id=? and log='checkpoint'", 1, id)
		if got := f.advance(field(second, "id")); got["status"] != "SUCCESS" {
			t.Fatal(got)
		}
		cancel := field(f.run("go", "stop", nil), "id")
		f.request("POST", "/runs/"+cancel+"/cancel", object{}, 201)
		if got := f.advance(cancel); got["status"] != "CANCELLED" {
			t.Fatal(got)
		}
		deadline := field(f.run("go", "limit", nil), "id")
		f.put(t, "update execution_flow_runs set execution_admitted_at=execution_admitted_at-301000 where id=?", deadline)
		if got := f.advance(deadline); got["status"] != "TIMED_OUT" {
			t.Fatal(got)
		}
		started := f.request("POST", "/flows/go/run-defaults", object{"version": 2, "idempotencyKey": "default"}, 201)
		if started["outcome"] != "STARTED" {
			t.Fatal(started)
		}
		f.request("POST", "/runs/"+field(started, "runId")+"/cancel", object{}, 201)
		if got := f.advance(field(started, "runId")); got["status"] != "CANCELLED" {
			t.Fatal(got)
		}
		rule := f.request("POST", "/triggers", object{"kind": "API", "flowId": "go", "name": "平台入口", "enabled": true}, 201)
		event := f.request("POST", "/triggers/"+field(rule, "id")+"/invoke", object{"eventId": "test-platform"}, 202)
		if event["status"] != "QUEUED" {
			t.Fatal(event)
		}
		f.request("POST", "/runs/"+field(event, "runId")+"/cancel", object{}, 201)
		if got := f.advance(field(event, "runId")); got["status"] != "CANCELLED" {
			t.Fatal(got)
		}
		for _, table := range []string{"servers", "tasks", "task_targets", "artifacts", "environments", "services", "execution_flow_runs where execution_server_id is not null or workspace_path is not null", "system_settings where key like 'entry-group:%' or key like 'entry-hold:%'"} {
			f.count(t, table, 0)
		}
	})
}
