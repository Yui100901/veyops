package taskworker

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestBusySSHEndpointDoesNotBlockOtherTargets(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		id, plan := seedJob(t, q, 2)
		plan.Targets[1].Host = "free-host"
		payload, err := json.Marshal(plan)
		if err != nil {
			t.Fatal(err)
		}
		statement(t, q, "update tasks set payload_json=$1 where id=$2", string(payload), id)
		statement(t, q, "update task_targets set host_snapshot='free-host' where server_id=$1", plan.Targets[1].ID)
		started := make(chan string, 2)
		h := NewHost(q, func(_ context.Context, target Target, _ string, _ func([]byte) error, _ func(context.Context) error) Result {
			started <- target.Host
			return success()
		}, t.TempDir(), 1)
		var releases []func()
		for range 4 {
			free, ok := h.Connections.TryAcquire("loopback:22", false)
			if !ok {
				t.Fatal("could not reserve fixture slot")
			}
			releases = append(releases, free)
			defer free()
		}
		if err := q.own(t.Context()); err != nil {
			t.Fatal(err)
		}
		j, err := q.claim(t.Context())
		if err != nil || j == nil || j.ID != id {
			t.Fatal(j, err)
		}
		members, err := q.members(t.Context(), j, plan)
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithTimeout(t.Context(), 6*time.Second)
		defer stop()
		done := make(chan error, 1)
		go func() { done <- h.dispatch(ctx, j, plan, members) }()
		for _, host := range []string{"free-host", "loopback"} {
			select {
			case got := <-started:
				if got != host {
					t.Fatalf("admitted %s before %s", got, host)
				}
			case <-ctx.Done():
				t.Fatal("no admission for", host)
			}
			releases[0]()
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestFlowOccupancySharesCommandAdmission(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		ctx := t.Context()
		id, plan := seedJob(t, q, 2)
		statement(t, q, "insert into projects(id,name,slug,created_by,created_at,updated_at) values('p','fixture','fixture','operator',0,0)")
		statement(t, q, "insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g','p',1,'{}',0,0)")
		statement(t, q, "insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values('v','g',1,1,'{}',0,'operator')")
		statement(t, q, "insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,execution_server_id,execution_admitted_at) values('flow','p','g',1,'f','release','operator','f','h','c','{}','RUNNING',0,$1,0)", plan.Targets[0].ID)
		statement(t, q, `insert into system_settings(key,value_json,updated_at) values('system:execution-defaults','{"maxConcurrentFlowsPerServer":1}',0)`)
		if err := q.own(ctx); err != nil {
			t.Fatal(err)
		}
		j, err := q.claim(ctx)
		if err != nil || j == nil || j.ID != id {
			t.Fatal(j, err)
		}
		bindings, err := q.members(ctx, j, plan)
		if err != nil {
			t.Fatal(err)
		}
		admit := func(i int, want bool) {
			t.Helper()
			got, err := q.admit(ctx, j, bindings[i])
			if err != nil || got != want {
				t.Fatal(i, got, err)
			}
		}
		admit(0, false)
		admit(1, true)
		statement(t, q, "update execution_flow_runs set status='SUCCESS',finished_at=1 where id='flow'")
		admit(0, true)
	})
}
