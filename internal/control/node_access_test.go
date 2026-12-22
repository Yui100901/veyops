package control

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
)

func TestNodeAccess(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		capability := nodeActionDef("admin.only")
		capability["permission"] = "ADMIN"
		f.create("node-capabilities", capability)
		a := f.device("plug", "私有插座")
		path := "nodes/" + a
		f.patch(path, object{"expectedRevision": 1, "bindings": []object{nodeRef("admin.only")}})
		for _, role := range []string{"ADMIN", "OPERATOR", "VIEWER"} {
			f.put(t, "update users set role=? where id='u'", role)
			if got := f.get("nodes")["total"]; got != float64(2) {
				t.Fatal(got)
			}
			bs := items(f.get(path)["bindings"])
			if at(bs[0], "canControl") != (role == "ADMIN") || at(bs[1], "canControl") != (role != "VIEWER") {
				t.Fatal(role, bs)
			}
			if role != "ADMIN" {
				f.api("POST", "nodes", object{}, 403)
				f.api("PATCH", path, object{"expectedRevision": 2, "state": "PAUSED"}, 403)
				f.api("DELETE", path+"?expectedRevision=2", nil, 403)
			}
		}
		f.put(t, "update users set role='OPERATOR' where id='u'")
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceUserPrefix+"u", encode(resourceScope{Restricted: true, Revision: "rev", ServerIDs: []string{f.server}, RunEnvironmentIDs: []string{"env"}}))
		for _, p := range []string{"nodes", path, "node-types", "node-categories", "node-capabilities", "servers", "tasks", "tasks/" + uuid.NewString()} {
			denied := f.api("GET", p, nil, 403)
			if strings.Contains(encode(denied), a) || strings.Contains(encode(denied), "私有插座") || at(denied, "details") != nil {
				t.Fatal(denied)
			}
		}
		f.api("POST", "commands/execute", object{"command": "true", "confirmed": true, "serverIds": []string{f.server}}, 403)
		f.count(t, "tasks", 0)
		f.count(t, "audit_logs where action='node.access.denied' and (details_json like ? or details_json like '%私有插座%')", 0, "%"+a+"%")
	})
}

func (f *nodeFixture) runSSHWorker(task string, expectedCalls int32) {
	t := f.t
	t.Helper()
	var calls atomic.Int32
	queue := taskworker.NewQueue(f.q.api.Database)
	queue.CheckNodeCommand = f.q.api.CheckNodeCommand
	host := taskworker.NewHost(queue, func(ctx context.Context, target taskworker.Target, cmd string, emit func([]byte) error, guard func(context.Context) error) taskworker.Result {
		if err := guard(ctx); err != nil {
			return taskworker.Result{Status: "FAILED"}
		}
		calls.Add(1)
		code := 0
		return taskworker.Result{Status: "SUCCESS", Exit: &code}
	}, t.TempDir(), 1)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- host.Run(ctx) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		var status string
		if err := f.q.row("select status from tasks where id=?", task).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if terminalTask(status) {
			if calls.Load() != expectedCalls || expectedCalls == 0 && status != "FAILED" || expectedCalls > 0 && status != "SUCCESS" {
				t.Fatalf("unexpected dispatch, calls=%d status=%s", calls.Load(), status)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("no terminal receipt")
}

func TestNodeCommandBoundary(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		cmd := object{"command": "true", "confirmed": true, "serverIds": []string{f.server}}
		f.patch("nodes/"+f.server, object{"expectedRevision": 1, "bindings": []object{{"id": "server.exec", "version": 1, "enabled": false}}})
		f.api("POST", "commands/preview", object{"serverIds": cmd["serverIds"]}, 403)
		f.api("POST", "commands/execute", cmd, 403)
		f.count(t, "tasks", 0)
		f.patch("nodes/"+f.server, object{"expectedRevision": 2, "bindings": []object{{"id": "server.exec", "version": 1, "enabled": true}}})
		allowed := f.create("commands/execute", cmd)
		f.runSSHWorker(field(allowed, "id"), 1)
		f.put(t, "update users set role='OPERATOR' where id='u'")
		grant := resourceScope{Restricted: true, Revision: "v1", ServerIDs: []string{f.server}, CommandServerIDs: []string{f.server}}
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceUserPrefix+"u", encode(grant))
		f.api("GET", "tasks/"+field(allowed, "id"), nil, 403)
		task := field(f.create("commands/execute", cmd), "id")
		grant.CommandServerIDs = nil
		grant.Revision = "revoked"
		f.put(t, "update system_settings set value_json=? where key=?", encode(grant), resourceUserPrefix+"u")
		f.runSSHWorker(task, 0)
		f.count(t, "task_steps where task_id=?", 0, task)
		f.count(t, "audit_logs where action='node.command.blocked' and resource_id=?", 1, task)
	})
}
func TestNodePendingCommand(t *testing.T) {
	for _, change := range []string{"role='VIEWER'", "status='DISABLED'"} {
		t.Run(change, func(t *testing.T) {
			controlDatabases(t, func(t *testing.T, driver, location string) {
				f := newNodeFixture(t, driver, location)
				id := field(f.create("commands/execute", object{"command": "true", "confirmed": true, "serverIds": []string{f.server}}), "id")
				f.put(t, "update users set "+change+" where id='u'")
				f.runSSHWorker(id, 0)
				f.count(t, "audit_logs where action='node.command.blocked' and resource_id=?", 1, id)
				f.count(t, "task_steps where task_id=?", 0, id)
			})
		})
	}
}
