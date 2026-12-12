package taskworker

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
)

func TestTaskHandoff(t *testing.T) {
	databasesAt(t, func(t *testing.T, db, _ *Queue, loc string) {
		ctx := t.Context()
		reader, err := store.Open(ctx, db.db.Dialect, loc, true)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		q := NewQueue(reader)
		q.AppTransfers, q.ServiceProtection, q.GraphCommands, q.Schedules = true, true, true, true
		q.ImageRebuilds, q.ImageOperations, q.DockerFleet, q.ConfigFiles = true, true, true, true
		q.CheckAgentRepair = func(context.Context, *sql.Tx, string, []byte) error {
			t.Fatal("preflight dispatched a repair")
			return nil
		}
		check := func(offline bool, want string) {
			t.Helper()
			err := q.CheckHandoff(ctx, offline)
			if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
				t.Fatalf("offline=%v want %q: %v", offline, want, err)
			}
			if err != nil && strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("task payload or lease owner leaked")
			}
		}
		check(true, "")
		id, _ := seedJob(t, db, 1)
		statement(t, db, "update tasks set available_at=9007199254740991 where id=$1", id)
		statement(t, db, `insert into tasks(id,task_type,created_by,payload_json,idempotency_key,created_at,updated_at)
   values('manager','IMAGE_REBUILD','operator','{"imageRebuild":{"serverId":null}}','image-rebuild:manager',1,1)`)
		check(true, "")
		statement(t, db, `update tasks set task_type='PIPELINE',payload_json='{"pipeline":{"secret":"PRIVATE"}}' where id=$1`, id)
		check(false, "") // awaiting approval
		check(true, "PIPELINE")
		statement(t, db, "update tasks set available_at=0 where id=$1", id)
		check(false, id)
		if status(t, db, id) != "PENDING" {
			t.Fatal("check changed task")
		}
		statement(t, db, `update tasks set task_type='COMMAND',payload_json='{"environment":{"token":"PRIVATE"}}' where id=$1`, id)
		check(false, "COMMAND")
		statement(t, db, `update tasks set task_type='OPERATION_PLAN',idempotency_key='ai-repair:job',payload_json='{"aiRepair":{"kind":"go-repair-v1"}}' where id=$1`, id)
		check(true, "")
		statement(t, db, `update tasks set task_type='SERVICE_PROTECTION',idempotency_key=null,payload_json='{}',status='RUNNING',lease_owner='PRIVATE',lease_expires_at=0 where id=$1`, id)
		check(false, "")
		check(true, "RUNNING")
		statement(t, db, `update tasks set status='CANCEL_REQUESTED',lease_owner='go-worker/restart' where id=$1`, id)
		check(true, "")
		statement(t, db, `update tasks set status='PENDING',lease_owner=null,lease_expires_at=null where id=$1`, id)
		statement(t, db, `update task_targets set status='SUCCESS' where task_id=$1`, id)
		check(true, "SERVICE_PROTECTION")
		statement(t, db, `update tasks set task_type='PIPELINE',status='NEEDS_ATTENTION' where id=$1`, id)
		check(true, "")
		check(false, "")
	})
}
