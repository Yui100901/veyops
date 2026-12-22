package control

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/taskworker"
)

// Exercise API -> run -> admitted worker -> durable receipts with a real
// temporary shell. The only test double is the SSH transport.
func checkGraphCommands(t *testing.T, q *request, server string, put func(string, ...any), publish func(int, object), post func(string, object, int) object, cancelRun func(string)) {
	t.Helper()
	sh := "/bin/sh"
	if runtime.GOOS == "windows" {
		sh = filepath.Join(os.Getenv("ProgramFiles"), "Git", "bin", "bash.exe")
		if _, err := os.Stat(sh); err != nil {
			t.Skip("Git Bash required for local worker")
		}
	}
	put("update execution_flow_runs set status='CANCELLED' where status in ('WAITING','RUNNING','QUEUED')")
	put("insert into system_settings(key,value_json,updated_at) values('system:execution-defaults',?,0)", encode(object{"maxConcurrentFlowsPerServer": 1}))
	input := object{"model": "FLOW_V2", "id": "start", "name": "target program", "nodes": []any{
		object{"id": "start", "name": "prepare", "type": "START", "start": object{"execution": object{"serverId": server}, "variables": []any{object{"key": "MESSAGE", "value": "hello '$HOME"}}}},
		object{"id": "write", "name": "write", "type": "SHELL", "shell": object{"command": "mkdir -p site && printf '%s' \"$MESSAGE\" > site/input"}},
		object{"id": "build", "name": "build", "type": "BUILD", "build": object{"installCommand": "test -s input", "buildCommand": "cp input result", "repoPath": "site"}},
		object{"id": "check", "name": "verify", "type": "CHECK", "shell": object{"command": "test \"$(cat site/result)\" = \"$MESSAGE\" && echo verified"}},
		object{"id": "end", "name": "finish", "type": "END"},
	}, "edges": []any{object{"from": "start", "to": "write"}, object{"from": "write", "to": "build"}, object{"from": "build", "to": "check"}, object{"from": "check", "to": "end"}}}
	publish(6, input)
	preview := post("preview", object{"version": 6}, 201)
	if len(items(preview["scripts"])) != 3 || strings.Contains(encode(preview), "hello") {
		t.Fatal(preview)
	}
	run := object{"version": 6, "idempotencyKey": "one-command-set", "expectedConfigurationHash": preview["configurationHash"]}
	put("update project_variables set value_text='after-review' where id='p'")
	post("run", run, 409)
	put("update project_variables set value_text='replacement' where id='p'")
	// No worker is polling yet. A cancelled pending command and its
	// siblings must not be dispatched when a worker subsequently starts.
	start := func(key string) string {
		t.Helper()
		return field(post("run-defaults", object{"version": 6, "idempotencyKey": key}, 201), "runId")
	}
	expect := func(run, status string, count int) {
		t.Helper()
		var got string
		var n int
		if err := q.row("select status,(select count(*) from execution_node_runs n where n.run_id=r.id and n.task_id is not null) from execution_flow_runs r where id=?", run).Scan(&got, &n); err != nil || got != status || n != count {
			t.Fatalf("run %q got %s/%d want %s/%d: %v", run, got, n, status, count, err)
		}
	}
	cancelled := start("cancel-pending")
	expect(cancelled, "RUNNING", 1)
	cancelRun(cancelled)
	expect(cancelled, "CANCELLED", 1)
	drift := start("drift")
	expect(drift, "RUNNING", 1)
	// A completed step cannot authorize the next one after key rotation.
	put("update tasks set status='SUCCESS',finished_at=? where id=(select task_id from execution_node_runs where run_id=? and node_id='write')", now(), drift)
	put("update task_targets set status='SUCCESS' where task_id=(select task_id from execution_node_runs where run_id=? and node_id='write')", drift)
	var credential, nonce string
	if err := q.row("select c.id,c.nonce from credentials c join servers s on s.credential_id=c.id where s.id=?", server).Scan(&credential, &nonce); err != nil {
		t.Fatal(err)
	}
	put("update credentials set nonce='rotated' where id=?", credential)
	if err := q.api.GraphRunner.Advance(t.Context(), drift); err != nil {
		t.Fatal(err)
	}
	expect(drift, "FAILED", 1)
	put("update credentials set nonce=? where id=?", nonce, credential)
	lost := start("lost-receipt")
	expect(lost, "RUNNING", 1)
	put("update tasks set status='RUNNING',lease_owner='go-worker/expired',lease_expires_at=1,attempt_count=1 where id=(select task_id from execution_node_runs where run_id=? and node_id='write')", lost)
	put("update task_targets set status='RUNNING' where task_id=(select task_id from execution_node_runs where run_id=? and node_id='write')", lost)
	// This run is behind the outstanding flow even at a different priority.
	queued := start("waiting-for-slot")
	expect(queued, "QUEUED", 0)
	cancelRun(queued)
	expect(queued, "CANCELLED", 0)
	root := t.TempDir()
	var calls atomic.Int32
	queue := taskworker.NewQueue(q.api.Database)
	queue.GraphCommands = true
	worker := taskworker.NewHost(queue, func(ctx context.Context, target taskworker.Target, command string, emit func([]byte) error, check func(context.Context) error) taskworker.Result {
		if err := check(ctx); err != nil || target.ID != server || target.CredentialNonce == "" {
			t.Errorf("lost authority %v", err)
			return taskworker.Result{Status: "NEEDS_ATTENTION"}
		}
		calls.Add(1)
		cmd := exec.CommandContext(ctx, sh, "-c", "export HOME=\"$PWD\"\n"+command)
		cmd.Dir = root
		data, err := cmd.CombinedOutput()
		if err != nil {
			if cmd.ProcessState != nil && (cmd.ProcessState.ExitCode() == 75 || cmd.ProcessState.ExitCode() == 76) {
				code := cmd.ProcessState.ExitCode()
				return taskworker.Result{Status: "FAILED", Phase: "DISPATCHED", Exit: &code}
			}
			t.Errorf("%v %s", err, data)
			return taskworker.Result{Status: "FAILED"}
		}
		if len(data) > 0 {
			if err := emit(data); err != nil {
				t.Error(err)
				return taskworker.Result{Status: "FAILED"}
			}
		}
		return taskworker.Result{Status: "SUCCESS"}
	}, t.TempDir(), 2)
	r := q.api.GraphRunner
	r.Guard = queue.CheckOwner
	r.Wake = worker.Wake
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	deadline := time.Now().Add(15 * time.Second)
	for !worker.State().Ready && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond * 10)
	}
	if !worker.State().Ready {
		t.Fatal("worker did not start")
	}
	if err := r.Advance(ctx, lost); err != nil {
		t.Fatal(err)
	}
	expect(lost, "NEEDS_ATTENTION", 1)
	if start("lost-receipt") != lost || calls.Load() != 0 {
		t.Fatal("recovered command was repeated")
	}
	a := post("run", run, 201)
	id := field(a, "id")
	if id == "" || a["status"] != "RUNNING" || field(post("run", run, 201), "id") != id {
		t.Fatal("command run", a)
	}
	for time.Now().Before(deadline) {
		var group sync.WaitGroup
		for range 2 {
			group.Go(func() {
				if err := r.Advance(ctx, id); err != nil {
					t.Error(err)
				}
			})
		}
		group.Wait()
		var status string
		if err := q.row("select status from execution_flow_runs where id=?", id).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if terminalTask(status) {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	result := post("run", run, 201)
	if result["status"] != "SUCCESS" || calls.Load() != 5 {
		rows, _ := q.rows("select name,status,error_summary from tasks order by created_at")
		t.Fatalf("run %v, nodes %+v, tasks %+v, dispatched %d", result["status"], result["nodes"], rows, calls.Load())
	}
	var count int
	if err := q.row("select count(*) from execution_node_runs n join tasks t on t.id=n.task_id join execution_flow_runs r on r.id=n.run_id where r.id=? and n.status='SUCCESS' and t.status='SUCCESS' and r.workspace_cleaned_at is not null", id).Scan(&count); err != nil || count != 4 {
		t.Fatal("linked tasks", count, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".veyops", "workspace", "typed-flow", id)); !os.IsNotExist(err) {
		t.Fatal("workspace not cleaned", err)
	}
	checkEntryLimits(t, q, input, publish, post, cancelRun)
}
