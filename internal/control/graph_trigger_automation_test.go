package control

import (
	"errors"
	"testing"

	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/Yui100901/veyops/internal/taskworker"
)

func TestNativeTriggerAutomationGrants(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		f.q.api.GraphRunner = graphadvance.New(f.q.api.Database)
		flow := obj(items(f.def["flows"])[0])
		nodes := items(flow["nodes"])
		nodes[1] = object{"id": "log", "name": "Write", "type": "SHELL", "shell": object{"command": "echo hi"}}
		f.put(t, "update execution_graph_versions set definition_json=?", encode(f.def))
		input := object{"kind": "WEBHOOK", "flowId": "start", "name": "Deploy", "enabled": true}
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "")
		f.post(t, "", input, 403)
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", " API, WEBHOOK ")
		f.post(t, "", input, 403)
		f.put(t, "update servers set automatic_execution_credential_nonce='ssh-token'")
		hook := f.post(t, "", input, 201)
		f.put(t, "update servers set automatic_execution_credential_nonce=null")
		send := func(key string) object {
			body := object{}
			return ruleResponse(t, f.call(t, "POST", "graph-webhooks/"+field(hook, "id"), body, signedHook(key, field(hook, "secret"), body, now()/1000)), 202)
		}
		if out := send("revoked"); out["status"] != "REJECTED" {
			t.Fatal(out)
		}
		f.count(t, "execution_flow_runs", 0)
		f.put(t, "update servers set automatic_execution_credential_nonce='ssh-token'")
		accepted := send("accepted")
		if accepted["status"] != "QUEUED" {
			t.Fatal(accepted)
		}
		f.count(t, "tasks where task_type='GRAPH_MODULE'", 1)
		check := func(want error) {
			t.Helper()
			tx, err := f.q.api.Database.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err = taskworker.CheckGraphAutomation(t.Context(), tx, field(accepted, "runId")); !errors.Is(err, want) {
				t.Fatalf("queued command authorization: got %v, want %v", err, want)
			}
		}
		check(nil)
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "API")
		check(taskworker.ErrLease)
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "WEBHOOK")
		f.put(t, "update servers set automatic_execution_credential_nonce=null")
		check(taskworker.ErrLease)
		f.put(t, "update servers set automatic_execution_credential_nonce='ssh-token'")
		f.put(t, "update users set role='OPERATOR' where id='u'")
		check(taskworker.ErrLease)
		f.put(t, "update users set role='ADMIN' where id='u'")
		check(nil)
		f.post(t, "/"+field(hook, "id")+"/rotate-secret", object{}, 201)
		check(taskworker.ErrLease)
	})
}
