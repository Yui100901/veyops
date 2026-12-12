package control

import (
	"context"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
)

func TestAgentFailureEvent(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		project, service, env := seedFailureSettings(t, f)
		api := f.q.api
		body := object{"pipeline": object{"projectId": project, "serviceId": service, "environmentId": env}, "targets": []sshTarget{}, "timeout": 1200, "imageRebuild": object{}}
		id := uuid.NewString()
		f.put(t, "insert into tasks(id,task_type,status,project_id,service_id,environment_id,created_by,payload_json,idempotency_key,created_at,updated_at) values(?,'IMAGE_REBUILD','PENDING',?,?,?,'u',?,?,1,1)", id, project, service, env, encode(body), "image-rebuild:"+id)
		queue := taskworker.NewQueue(api.Database)
		queue.ImageRebuilds = true
		queue.RecordAgentFailure = api.RecordAgentFailure
		worker := taskworker.NewHost(queue, nil, t.TempDir(), 1)
		worker.ImageRebuild = func(context.Context, *taskworker.Job, func(context.Context) error) (taskworker.PublishRebuild, taskworker.Result) {
			return nil, taskworker.Result{Status: "FAILED", Message: "build failed"}
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- worker.Run(ctx) }()
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()
		var status string
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if err := f.q.row("select status from tasks where id=?", id).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if status == "FAILED" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if status != "FAILED" {
			t.Fatal(status)
		}
		if err := f.q.row("select status from ai_failure_incidents where task_id=?", id).Scan(&status); err != nil || status != "PENDING" {
			t.Fatal(status, err)
		}
		uncertain := seedFailureIncident(t, f, project, service, env, "PENDING")
		f.put(t, "delete from ai_failure_incidents where task_id=?", uncertain)
		f.put(t, "update tasks set status='NEEDS_ATTENTION' where id=?", uncertain)
		if _, err := f.q.jobTransaction(func() (any, error) {
			for _, source := range []string{id, uncertain, uncertain} {
				if err := api.RecordAgentFailure(ctx, f.q.tx, source, now()); err != nil {
					return nil, err
				}
			}
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := f.q.row("select status from ai_failure_incidents where task_id=? and findings_json like '%STATE_UNCERTAIN%'", uncertain).Scan(&status); err != nil || status != "MANUAL" {
			t.Fatal(status, err)
		}
		var received int
		if err := f.q.row("select count(*) from audit_logs where action='ai.failure.receive'").Scan(&received); err != nil || received != 2 {
			t.Fatal(received, err)
		}
	})
}
