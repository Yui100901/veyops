package taskworker

import "testing"

func TestCommandWaitsForRemoteDeliveryTarget(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		ctx := t.Context()
		id, plan := seedJob(t, q, 1)
		// Rows from an already-running Nest pipeline can predate queue ordering.
		// A graph-style key alone cannot claim a reservation for this target.
		statement(t, q, `insert into tasks(id,task_type,status,created_by,payload_json,idempotency_key,created_at,updated_at) values('delivery','PIPELINE','RUNNING','operator','{}','execution-flow:node',0,0)`)
		statement(t, q, `insert into task_targets(id,task_id,server_id,server_name_snapshot,host_snapshot,status) values('delivery-target','delivery',$1,'target','loopback','RUNNING')`, plan.Targets[0].ID)
		statement(t, q, `insert into system_settings(key,value_json,updated_at) values('system:execution-defaults','{"maxConcurrentFlowsPerServer":1}',0)`)
		if err := q.own(ctx); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"PIPELINE", "GRAPH_MODULE"} {
			statement(t, q, `update tasks set task_type=$1 where id='delivery'`, kind)
			if job, err := q.claim(ctx); err != nil || job != nil {
				t.Fatalf("command bypassed active %s target: job=%v err=%v", kind, job, err)
			}
		}
		statement(t, q, `update task_targets set status='SUCCESS' where id='delivery-target'`)
		job, err := q.claim(ctx)
		if err != nil || job == nil || job.ID != id {
			t.Fatalf("command did not resume: job=%v err=%v", job, err)
		}
	})
}
