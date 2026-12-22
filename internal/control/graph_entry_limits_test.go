package control

import (
	"testing"
	"time"
)

func checkEntryLimits(t *testing.T, q *request, input object, publish func(int, object), post func(string, object, int) object, cancelRun func(string)) {
	t.Helper()
	nodes := items(input["nodes"])
	start := obj(at(nodes[0], "start"))
	start["scheduling"] = object{"mode": "PARALLEL", "timeoutSeconds": 60}
	cfg := obj(at(nodes[2], "build"))
	cfg["retry"] = object{"count": 1, "backoffSeconds": 1, "exitCodes": []int{75}, "safeToRepeat": true}
	cfg["buildCommand"] = "if [ ! -f attempted ]; then touch attempted; exit 75; fi; cp input result"
	await := func(id, want string) {
		t.Helper()
		until := time.Now().Add(18 * time.Second)
		var status string
		for time.Now().Before(until) {
			if err := q.api.GraphRunner.Advance(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if err := q.row("select status from execution_flow_runs where id=?", id).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if want == status {
				return
			}
			if terminalTask(status) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		nodes, _ := q.rows("select name,status,log from execution_node_runs where run_id=?", id)
		t.Fatalf("%s want %s got %s %+v", id, want, status, nodes)
	}
	startRun := func(version int, key string) string {
		t.Helper()
		publish(version, input)
		body := object{"version": version, "idempotencyKey": key}
		created := post("run-defaults", body, 201)
		if id := field(created, "runId"); id != "" {
			return id
		}
		t.Fatal(created)
		return ""
	}
	check := func(id, key, status string, want int) {
		t.Helper()
		var got int
		if err := q.row("select count(*) from execution_node_runs n join task_steps s on s.task_id=n.task_id where n.run_id=? and s.step_key=? and s.status=?", id, key, status).Scan(&got); err != nil || got != want {
			t.Fatal(id, key, status, got, want, err)
		}
	}
	ok := startRun(7, "transient")
	await(ok, "SUCCESS")
	check(ok, "build", "FAILED", 1)
	check(ok, "build.retry.1", "SUCCESS", 1)
	check(ok, "install", "SUCCESS", 1)
	check(ok, "script", "SUCCESS", 2)
	check(ok, "cleanup", "SUCCESS", 1)
	if field(post("run-defaults", object{"version": 7, "idempotencyKey": "transient"}, 201), "runId") != ok {
		t.Fatal("reissued after retry")
	}
	cfg["buildCommand"] = "exit 75"
	permanent := startRun(8, "permanent")
	await(permanent, "FAILED")
	check(permanent, "build.retry.1", "FAILED", 1)
	check(permanent, "script", "SUCCESS", 1)
	check(permanent, "cleanup", "SUCCESS", 0)
	var project string
	if err := q.row("select project_id from execution_flow_runs where id=?", ok).Scan(&project); err != nil {
		t.Fatal(err)
	}
	view, err := q.graphRunDetail(project, ok)
	attempts, _ := view["stepAttempts"].([]object)
	if err != nil || len(attempts) != 2 || at(view, "executionLimit", "expiresAt") == nil {
		t.Fatal(err, view["stepAttempts"], view["executionLimit"])
	}
	cfg["buildCommand"] = "exit 76"
	fatal := startRun(9, "fatal")
	await(fatal, "FAILED")
	check(fatal, "build.retry.1", "FAILED", 0)
	obj(nodes[4])["finish"] = object{"workspaceRetention": "ALWAYS_CLEAN"}
	input["nodes"] = []any{nodes[0], nodes[1], object{"id": "hold", "name": "hold", "type": "DELAY", "delaySeconds": 300}, nodes[4]}
	input["edges"] = []any{object{"from": "start", "to": "write"}, object{"from": "write", "to": "hold"}, object{"from": "hold", "to": "end"}}
	for i, key := range []string{"timeout", "stop"} {
		id := startRun(10+i, key)
		await(id, "WAITING")
		if i == 0 {
			if _, err := q.exec("update execution_flow_runs set execution_admitted_at=? where id=?", now()-60001, id); err != nil {
				t.Fatal(err)
			}
			await(id, "TIMED_OUT")
			view, err := q.graphRunDetail(project, id)
			if err != nil || at(view, "executionLimit", "timedOut") != true || len(items(at(view, "executionLimit", "nodeIds"))) == 0 {
				t.Fatal(err, view["executionLimit"])
			}
		} else {
			cancelRun(id)
			await(id, "CANCELLED")
		}
		check(id, "cleanup", "SUCCESS", 1)
		check(id, "capture", "SUCCESS", 0)
	}
}
