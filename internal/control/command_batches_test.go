package control

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
)

func (f *actionFixture) sshRoom() ([]string, object) {
	ids := []string{}
	for i := 10; i >= 1; i-- {
		id := uuid.NewString()
		f.put(f.t, `insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at)
 select ?,?,?,username,credential_id,host_key_fingerprint,0,0 from servers where id=?`, id, fmt.Sprintf("Web-%02d", i), fmt.Sprintf("127.0.0.%d", i+1), f.server)
		ids = append(ids, id)
	}
	ids = append(ids, f.server)
	group := f.group("Web 集群", ids...)
	input := actionInput(object{"groupId": group["id"]}, "server.exec", object{"command": "printf hello"})
	input["policy"] = batchPolicy()
	return ids, input
}

func (f *actionFixture) sshQueue(run func(taskworker.Target) taskworker.Result) func() {
	q := taskworker.NewQueue(f.q.api.Database)
	q.CheckNodeCommand = f.q.api.CheckNodeCommand
	q.CommandBatches = f.q.api
	h := taskworker.NewHost(q, func(ctx context.Context, target taskworker.Target, cmd string, emit func([]byte) error, guard func(context.Context) error) taskworker.Result {
		if e := guard(ctx); e != nil {
			return taskworker.Result{Status: "FAILED"}
		}
		return run(target)
	}, f.t.TempDir(), 1)
	ctx, cancel := context.WithCancel(f.t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	return func() {
		cancel()
		if e := <-done; e != nil {
			f.t.Fatal(e)
		}
	}
}

func TestCommandBatches(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		ids, input := f.sshRoom()
		p := f.previewAction(input)
		if len(items(p["batches"])) != 3 || at(items(p["members"])[0], "id") != ids[0] {
			t.Fatal(p)
		}
		f.api("POST", "commands/execute", object{"command": "true", "serverIds": ids, "confirmed": true, "strategy": "BATCHED"}, 400)
		for _, tc := range []struct {
			mode          string
			fails         []int
			calls         int
			want, verdict string
		}{
			{"canary", []int{0}, 1, "FAILED", "CANCELLED"},
			{"partial", []int{2}, 11, "PARTIAL_FAILED", "PASSED"},
			{"below", []int{3, 5}, 6, "PARTIAL_FAILED", "STOPPED"},
			{"unknown", []int{5}, 6, "NEEDS_ATTENTION", "PAUSED"},
			{"stop", []int{1}, 3, "PARTIAL_FAILED", "STOPPED"},
			{"revoke", nil, 1, "PARTIAL_FAILED", "CANCELLED"},
		} {
			policy := batchPolicy()
			if tc.mode == "stop" {
				policy["failurePolicy"] = "STOP"
			}
			input["policy"] = policy
			task := f.submitAction(input)
			var mu sync.Mutex
			peak, active := 0, 0
			done := map[int]bool{}
			stop := f.sshQueue(func(target taskworker.Target) taskworker.Result {
				index := slices.Index(ids, target.ID)
				mu.Lock()
				if index < 0 || done[index] || index >= 1 && !done[0] || index >= 6 && len(done) < 6 {
					t.Errorf("out of order %s at %d %v", tc.mode, index, done)
				}
				active++
				peak = max(active, peak)
				mu.Unlock()
				time.Sleep(45 * time.Millisecond)
				if tc.mode == "revoke" && index == 0 {
					_, err := f.q.api.Database.ExecContext(t.Context(), f.q.bind("update node_bindings set enabled=0 where node_id=?"), ids[1])
					if err != nil {
						t.Error(err)
					}
				}
				mu.Lock()
				active--
				done[index] = true
				mu.Unlock()
				code := 0
				if slices.Contains(tc.fails, index) {
					if tc.mode == "unknown" {
						return taskworker.Result{Status: "NEEDS_ATTENTION"}
					}
					code = 2
					return taskworker.Result{Status: "FAILED", Exit: &code}
				}
				return taskworker.Result{Status: "SUCCESS", Exit: &code}
			})
			detail := func() object { defer stop(); return f.waitDeviceStatus(task, tc.want) }()
			batches := items(detail["nodeBatches"])
			if peak > 2 || tc.mode == "partial" && peak != 2 || tc.mode == "stop" && len(done) > tc.calls || tc.mode != "stop" && len(done) != tc.calls || at(batches[1], "status") != tc.verdict {
				t.Fatalf("mode %s peak %d calls %v batches %v", tc.mode, peak, done, batches)
			}
			f.count(t, "audit_logs where action='node.action.batch.decided' and resource_id=?", 3, task)
			targets := items(f.api("GET", "tasks/"+task+"/targets", nil, 200))
			for i, v := range targets {
				if at(v, "serverId") != ids[i] || at(v, "canRetry") != (at(v, "status") == "FAILED" && tc.mode != "unknown") {
					t.Fatal(tc.mode, i, v)
				}
			}
			if tc.mode == "canary" {
				f.count(t, "audit_logs where action='node.action.batch.opened' and resource_id=?", 1, task)
				f.api("POST", "commands/preview", object{"sourceTaskId": task, "serverIds": []string{ids[1]}}, 409)
				f.api("POST", "tasks/"+task+"/targets/"+field(obj(targets[1]), "id")+"/retry", object{"confirmed": true}, 409)
				retry := f.create("tasks/"+task+"/targets/"+field(obj(targets[0]), "id")+"/retry", object{"confirmed": true})
				f.runSSHWorker(field(retry, "id"), 1)
			}
		}
	})
}

func TestCommandBatchRecovery(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		ids, input := f.sshRoom()
		id := f.submitAction(input)
		f.api("POST", "tasks/"+id+"/cancel", object{}, 201)
		f.count(t, "node_action_batches where task_id=? and status='CANCELLED' and decided_at is not null", 3, id)
		task := f.submitAction(input)
		f.put(t, "update tasks set status='RUNNING',lease_owner='go-worker/expired',lease_expires_at=1 where id=?", task)
		f.put(t, "update node_action_batches set status='RUNNING',started_at=1 where task_id=? and sequence=1", task)
		f.put(t, "update task_targets set status='RUNNING',started_at=1 where task_id=? and server_id=?", task, ids[0])
		stop := f.sshQueue(func(taskworker.Target) taskworker.Result {
			t.Error("replayed")
			return taskworker.Result{Status: "FAILED"}
		})
		defer stop()
		detail := f.waitDeviceStatus(task, "NEEDS_ATTENTION")
		if at(items(detail["nodeBatches"])[0], "status") != "PAUSED" {
			t.Fatal(detail)
		}
		f.count(t, "node_action_batches where task_id=? and status='CANCELLED'", 2, task)
	})
}
