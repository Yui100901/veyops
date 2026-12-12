package taskworker

import (
	"context"
	"encoding/json"
	"testing"
)

func TestFleetLateReceiptCannotRewriteItem(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		ctx := t.Context()
		id, p := seedJob(t, q, 1)
		p.Steps[0].Command = ""
		raw, _ := json.Marshal(p)
		statement(t, q, "update tasks set task_type='DOCKER_FLEET',payload_json=$1 where id=$2", string(raw), id)
		statement(t, q, "insert into docker_fleet_batches(id,kind,actor,options,created_at,expires_at,attempt) values('batch','CLEAN','operator','{}',0,1,1)")
		statement(t, q, "insert into docker_fleet_items(id,batch_id,server_id,name,item_kind,plan,status,message,task_id,attempt,observed_at) values('item','batch',$1,'orders','volume','{}','QUEUED','pending',$2,1,0)", p.Targets[0].ID, id)
		if err := q.own(ctx); err != nil {
			t.Fatal(err)
		}
		if j, e := q.claim(ctx); e != nil || j != nil {
			t.Fatal("mixed host must not claim fleet", j, e)
		}
		q.DockerFleet = true
		j, e := q.claim(ctx)
		if e != nil || j == nil {
			t.Fatal("missing standalone claim", e)
		}
		h := NewHost(q, nil, t.TempDir(), 1)
		calls := 0
		h.DockerFleet = func(c context.Context, j *Job, b Binding, guard func(context.Context) error) Result {
			calls++
			if err := guard(c); err != nil {
				t.Error(err)
			}
			statement(t, q, "update tasks set lease_expires_at=0 where id=$1", id)
			if err := guard(c); err == nil {
				t.Error("expired owner permitted")
			}
			r := success()
			r.Fleet = &FleetReceipt{Item: "item", Status: "DONE", Message: "late"}
			return r
		}
		h.runJob(ctx, j)
		if e = q.recover(ctx); e != nil {
			t.Fatal(e)
		}
		var receipt string
		if e = q.db.QueryRow("select status from docker_fleet_items where id='item'").Scan(&receipt); e != nil || receipt != "QUEUED" || calls != 1 || status(t, q, id) != "NEEDS_ATTENTION" {
			t.Fatal(receipt, calls, status(t, q, id), e)
		}
		if j, e = q.claim(ctx); e != nil || j != nil {
			t.Fatal("uncertain removal requeued", j, e)
		}
	})
}
