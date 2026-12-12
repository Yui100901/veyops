package taskworker

import (
	"testing"
)

func TestManagerRebuildAdmission(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		ctx := t.Context()
		if err := q.own(ctx); err != nil {
			t.Fatal(err)
		}
		defer q.release(ctx)
		other, _ := seedJob(t, q, 0)
		manager, _ := seedJob(t, q, 0)
		missing, _ := seedJob(t, q, 0)
		statement(t, q, `update tasks set task_type='IMAGE_REBUILD',idempotency_key='image-rebuild:'||id,payload_json='{"imageRebuild":{"serverId":"missing"}}' where id=$1`, missing)
		statement(t, q, `update tasks set task_type='IMAGE_REBUILD',idempotency_key='image-rebuild:'||id,payload_json='{"imageRebuild":{"mode":"GIT"}}' where id=$1`, manager)
		if j, err := q.claim(ctx); err != nil || j != nil {
			t.Fatal("mixed host unexpectedly claimed rebuild", j, err)
		}
		q.ImageRebuilds = true
		j, err := q.claim(ctx)
		if err != nil || j == nil || j.ID != manager {
			t.Fatal("manager rebuild not admitted", j, err)
		}
		if j, err = q.claim(ctx); err != nil || j != nil {
			t.Fatal("remote task missing target should not be claimed", j, err)
		}
		statement(t, q, "update tasks set lease_expires_at=1 where id=$1", manager)
		if err = q.recover(ctx); err != nil {
			t.Fatal(err)
		}
		if status(t, q, manager) != "NEEDS_ATTENTION" || status(t, q, other) != "PENDING" || status(t, q, missing) != "PENDING" {
			t.Fatal("interrupted manager operation must not be dispatched twice")
		}
	})
}
