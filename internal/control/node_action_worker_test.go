package control

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/taskworker"
)

func (f *actionFixture) worker() func() { return f.workerSlots(4) }
func (f *actionFixture) workerSlots(slots int) func() {
	f.t.Helper()
	t := f.t
	q := taskworker.NewQueue(f.q.api.Database)
	q.NodeActions = f.q.api
	q.CheckNodeCommand = f.q.api.CheckNodeCommand
	if e := q.CheckHandoff(t.Context(), true); e != nil {
		t.Fatal(e)
	}
	h := taskworker.NewHost(q, nil, t.TempDir(), slots)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(18 * time.Second):
			t.Error("worker did not stop")
		}
	})
	t.Cleanup(stop)
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
		if h.State().Ready {
			return stop
		}
		select {
		case e := <-done:
			done <- e
			t.Fatal("worker exited", e)
		default:
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("worker not ready")
	return nil
}

func (f *actionFixture) waitDeviceStatus(task string, want string) object {
	f.t.Helper()
	var status string
	for end := time.Now().Add(12 * time.Second); time.Now().Before(end); {
		if err := f.q.row("select status from tasks where id=?", task).Scan(&status); err != nil {
			f.t.Fatal(err)
		}
		if status == want {
			return f.get("tasks/" + task)
		}
		if terminalTask(status) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	f.t.Fatalf("task %s=%s want %s data=%.1500s", task, status, want, encode(f.get("tasks/"+task)))
	return nil
}
func (f *actionFixture) waitOperation(op, status string) {
	f.t.Helper()
	var got string
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); {
		if err := f.q.row("select status from node_action_targets where operation_id=?", op).Scan(&got); err != nil {
			f.t.Fatal(err)
		}
		if got == status {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatalf("operation %s=%s want %s", op, got, status)
}

func (f *actionFixture) peer(reply func(object) string) *atomic.Int32 {
	var calls atomic.Int32
	f.gatewayPeer(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var action object
		if r.URL.Path != "/actions" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+testGatewaySecret || json.NewDecoder(r.Body).Decode(&action) != nil ||
			action["operation"] != "relay.set" || at(action, "parameters", "enabled") != true || at(action, "parameters", "on") != nil || action["gatewayId"] != f.gateway["id"] ||
			action["operationId"] == nil || at(action, "capability", "key") != "power.set" || strings.Contains(encode(action), f.ga) {
			f.t.Error("invalid dispatch packet")
			w.WriteHeader(400)
			return
		}
		status := reply(action)
		switch status {
		case "OFFLINE":
			w.WriteHeader(503)
			return
		case "MISMATCH":
			_ = json.NewEncoder(w).Encode(object{"operationId": "other", "status": "SUCCESS"})
			return
		case "INVALID":
			_ = json.NewEncoder(w).Encode(object{"operationId": action["operationId"], "status": "SUCCESS", "result": object{"secret": testGatewaySecret}})
			return
		}
		_ = json.NewEncoder(w).Encode(object{"operationId": action["operationId"], "status": status})
	})
	return &calls
}
func (f *actionFixture) callback(node, outcome string) object {
	external := "socket-A"
	if node == f.b {
		external = "socket-B"
	}
	return object{"nodeId": node, "externalId": external, "gatewayId": f.gateway["id"], "capability": object{"key": "power.set", "version": 1}, "status": outcome}
}
func (f *actionFixture) op(task, node string) string {
	f.t.Helper()
	var id string
	if e := f.q.row("select operation_id from node_action_targets where node_id=? and task_id=?", node, task).Scan(&id); e != nil {
		f.t.Fatal(e)
	}
	return id
}

func TestNodeWorkerReceipts(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		calls := f.peer(func(o object) string {
			if o["nodeId"] == f.a {
				return "SUCCESS"
			}
			return "ACCEPTED"
		})
		task := f.submitAction(f.whole())
		operation := f.op(task, f.b)
		path := "node-actions/" + operation + "/receipt"
		ok := f.callback(f.b, "SUCCESS")
		f.devicePost(path, f.gb, ok, 409)
		if e := taskworker.NewQueue(f.q.api.Database).CheckHandoff(t.Context(), true); e == nil {
			t.Fatal("legacy owner accepted device tasks")
		}
		stop := f.worker()
		f.waitOperation(operation, "ACCEPTED")
		f.waitOperation(f.op(task, f.a), "SUCCESS")
		f.devicePost(path, token, ok, 401)
		f.devicePost(path, f.ga, ok, 401)
		f.devicePost(path, f.ga, f.callback(f.a, "SUCCESS"), 403)
		f.api("POST", path, ok, 401)
		for _, k := range []string{"gatewayId", "externalId"} {
			bad := f.callback(f.b, "SUCCESS")
			bad[k] = "wrong"
			f.devicePost(path, f.gb, bad, 403)
		}
		f.devicePost("nodes/"+f.s+"/reports", token, climateMessage("heartbeat", now(), 23, 45), 200)
		f.count(t, "tasks where status='RUNNING'", 1)
		first := f.devicePost(path, f.gb, ok, 200)
		if first["disposition"] != "APPLIED" || encode(f.devicePost(path, f.gb, ok, 200)) != encode(first) {
			t.Fatal(first)
		}
		f.devicePost(path, f.gb, f.callback(f.b, "FAILED"), 409)
		got := f.waitDeviceStatus(task, "SUCCESS")
		stop()
		if len(items(got["nodeTargets"])) != 2 || at(got, "result", "success") != float64(2) || at(got, "nodeAction", "source", "name") != "机柜供电" {
			t.Fatal(got)
		}
		if calls.Load() != 2 {
			t.Fatal("unexpected sends", calls.Load())
		}
		f.count(t, "node_receipt_evidence where operation_id=?", 2, operation)
		f.count(t, "operations_notices where href=? and user_id='u'", 1, "#/tasks/"+task)
		f.count(t, "task_steps", 0)
		targets := items(f.api("GET", "tasks/"+task+"/targets", nil, 200))
		if len(targets) != 2 || at(targets[0], "nodeId") != f.b || at(targets[0], "exitCode") != nil || len(items(at(targets[0], "receipts"))) != 2 {
			t.Fatal(targets)
		}
		center := f.get("tasks/center")
		if at(items(center["items"])[0], "nodeAction", "name") != "power.set" {
			t.Fatal(center)
		}
		for _, s := range []string{testGatewaySecret, f.ga, f.gb, token, "parametersSealed", "binding_stamp", "credentialId", "sshFailure"} {
			if strings.Contains(encode([]any{got, targets, center}), s) {
				t.Fatal("task disclosed private configuration")
			}
			f.count(t, "audit_logs where details_json like ?", 0, "%"+s+"%")
		}
	})
}
func TestNodeWorkerTimeoutAndReview(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		var mode atomic.Value
		mode.Store("ACCEPTED")
		calls := f.peer(func(o object) string { return mode.Load().(string) })
		one := powerAction(object{"nodeId": f.a})
		one["policy"] = object{"receiptTimeoutSeconds": 1}
		task := f.submitAction(one)
		op := f.op(task, f.a)
		stop := f.worker()
		f.waitDeviceStatus(task, "NEEDS_ATTENTION")
		stop()
		path := "node-actions/" + op
		late := f.devicePost(path+"/receipt", f.ga, f.callback(f.a, "SUCCESS"), 200)
		if late["disposition"] != "LATE" {
			t.Fatal(late)
		}
		f.api("DELETE", "tasks/"+task, nil, 409)
		f.api("POST", nodePreviewPath, one, 409)
		f.count(t, "tasks where status='NEEDS_ATTENTION'", 1)
		input := object{"outcome": "SUCCESS", "note": "根据现场电表核实"}
		f.put(t, "update users set role='OPERATOR' where id='u'")
		f.api("POST", path+"/resolve", input, 403)
		f.put(t, "update users set role='ADMIN' where id='u'")
		f.api("POST", path+"/resolve", object{"outcome": "SUCCESS", "note": f.ga}, 400)
		f.api("POST", path+"/resolve", input, 200)
		f.api("POST", path+"/resolve", input, 409)
		got := f.get("tasks/" + task)
		if got["status"] != "SUCCESS" || at(items(got["nodeTargets"])[0], "resolution") != input["note"] {
			t.Fatal(got)
		}
		f.count(t, "audit_logs where action='node.action.resolve'", 1)
		if calls.Load() != 1 {
			t.Fatal("timeout retried", calls.Load())
		}
		for i, reply := range []string{"INVALID", "MISMATCH", "OFFLINE"} {
			mode.Store(reply)
			id := f.submitAction(one)
			stop = f.worker()
			v := f.waitDeviceStatus(id, "NEEDS_ATTENTION")
			stop()
			if strings.Contains(encode(v), testGatewaySecret) || calls.Load() != int32(i+2) {
				t.Fatal("unsafe reply")
			}
			f.api("POST", "node-actions/"+f.op(id, f.a)+"/resolve", object{"outcome": "FAILED", "note": "核实未生效"}, 200)
			f.count(t, "tasks where id=? and status='FAILED'", 1, id)
		}
	})
}

func TestNodeWorkerCancellation(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		calls := f.peer(func(o object) string { return "ACCEPTED" })
		group := f.whole()
		group["policy"] = object{"strategy": "SEQUENTIAL", "failurePolicy": "STOP"}
		before := f.submitAction(group)
		f.create("tasks/"+before+"/cancel", object{})
		f.count(t, "node_action_targets where task_id=? and status='CANCELLED' and sent_at is null", 2, before)
		id := f.submitAction(group)
		stop := f.worker()
		f.waitOperation(f.op(id, f.b), "ACCEPTED")
		f.create("tasks/"+id+"/cancel", object{})
		f.waitDeviceStatus(id, "NEEDS_ATTENTION")
		stop()
		f.count(t, "node_action_targets where task_id=? and status='CANCELLED' and sent_at is null and node_id=?", 1, id, f.a)
		f.count(t, "node_action_targets where task_id=? and status='NEEDS_ATTENTION' and sent_at is not null and node_id=?", 1, id, f.b)
		if calls.Load() != 1 {
			t.Fatal("unexpected dispatch", calls.Load())
		}
	})
}

func TestNodeWorkerAuthorization(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		calls := f.peer(func(o object) string { return "SUCCESS" })
		for _, auth := range []string{"status='DISABLED'", "role='VIEWER'", "must_change_password=1"} {
			id := f.submitAction(f.whole())
			f.put(t, "update users set "+auth+" where id='u'")
			stop := f.worker()
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
				var state string
				if err := f.q.row("select status from tasks where id=?", id).Scan(&state); err != nil {
					t.Fatal(err)
				}
				if state == "FAILED" {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			stop()
			f.count(t, "tasks where id=? and status='FAILED'", 1, id)
			f.count(t, "audit_logs where resource_id=? and action='node.action.blocked'", 2, id)
			f.put(t, "update users set status='ACTIVE',role='ADMIN',must_change_password=0 where id='u'")
		}
		id := f.submitAction(f.whole())
		f.identity(f.a, "power.set", "RECEIPT", "ROTATE")
		stop := f.worker()
		f.waitDeviceStatus(id, "PARTIAL_FAILED")
		stop()
		f.count(t, "node_action_targets where task_id=? and node_id=? and sent_at is null and status='FAILED'", 1, id, f.a)
		if calls.Load() != 1 {
			t.Fatal("dispatched revoked operation", calls.Load())
		}
	})
}

func TestNodeWorkerSerialization(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		first := f.submitAction(powerAction(object{"nodeId": f.a}))
		second := f.submitAction(powerAction(object{"nodeId": f.a}))
		other := f.submitAction(powerAction(object{"nodeId": f.b}))
		op := f.op(first, f.a)
		calls := f.peer(func(o object) string {
			if o["operationId"] == op {
				return "ACCEPTED"
			}
			return "SUCCESS"
		})
		stop := f.worker()
		if driver == "postgres" {
			defer f.worker()()
		}
		f.waitOperation(op, "ACCEPTED")
		f.waitDeviceStatus(other, "SUCCESS")
		f.count(t, "tasks where id=? and status='PENDING'", 1, second)
		f.devicePost("node-actions/"+op+"/receipt", f.ga, f.callback(f.a, "FAILED"), 200)
		f.waitDeviceStatus(first, "FAILED")
		f.waitDeviceStatus(second, "SUCCESS")
		stop()
		if calls.Load() != 3 {
			t.Fatal("worker duplicate", calls.Load())
		}
	})
}
