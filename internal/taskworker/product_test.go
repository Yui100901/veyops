package taskworker

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/modules"
)

func TestProductClaimAndHandoff(t *testing.T) {
	databasesAt(t, func(t *testing.T, q, next *Queue, _ string) {
		ctx := t.Context()
		id, _ := seedJob(t, q, 1)
		p, err := modules.Resolve("core,access,credentials,resources,nodes,servers,monitor")
		if err != nil {
			t.Fatal(err)
		}
		q.Plan = p
		if err = q.own(ctx); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"GRAPH_MODULE", "COMMAND"} {
			statement(t, q, "update tasks set task_type=$1 where id=$2", kind, id)
			for _, offline := range []bool{false, true} {
				if err = q.CheckHandoff(ctx, offline); err == nil || !strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), kind) {
					t.Fatal(err)
				}
			}
			if job, e := q.claim(ctx); job != nil || e != nil || status(t, q, id) != "PENDING" {
				t.Fatal(job, e)
			}
		}
		if err = q.release(ctx); err != nil {
			t.Fatal(err)
		}
		next.Plan, _ = modules.Resolve("core,access,credentials,resources,nodes,servers,operations")
		if err = next.CheckHandoff(ctx, true); err != nil {
			t.Fatal(err)
		}
		if err = next.own(ctx); err != nil {
			t.Fatal(err)
		}
		job, e := next.claim(ctx)
		if e != nil || job == nil || job.ID != id || job.Attempt != 1 {
			t.Fatal(job, e)
		}
		if job, e = next.claim(ctx); job != nil || e != nil {
			t.Fatal("claimed twice", job, e)
		}
	})
}
