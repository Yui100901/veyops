package control

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestGraphTargetFacts(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		f.q.api.GraphRunner = f.q.api.graphRunner()
		const linux = "os=debian\napt-get=available\nyum=available\nprobeComplete=1\n"
		var reply atomic.Value
		reply.Store(linux)
		var calls atomic.Int32
		remote := runtimeLogFixture{unitAction: func(ch ssh.Channel, cmd string) bool {
			calls.Add(1)
			if !strings.Contains(cmd, "/etc/os-release") || !strings.Contains(cmd, "probeComplete=1") {
				t.Error("unexpected command")
			}
			fmt.Fprint(ch, reply.Load().(string))
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
			return true
		}}
		port, fp := remote.start(t)
		key, err := f.q.api.Vault.Seal(map[string]string{"password": "private-host"})
		if err != nil {
			t.Fatal(err)
		}
		f.put(t, "update credentials set ciphertext=?,nonce=?,auth_tag=?", key.Ciphertext, key.Nonce, key.Tag)
		f.put(t, "update servers set port=?,host_key_fingerprint=?", port, fp)
		flow := obj(items(f.def["flows"])[0])
		nodes := items(flow["nodes"])
		flow["nodes"] = []any{nodes[0],
			object{"id": "os", "name": "OS", "type": "CONDITION", "condition": object{"targetFact": "OS", "value": "debian"}},
			object{"id": "pm", "name": "Package", "type": "SWITCH", "switch": object{"targetFact": "PACKAGE_MANAGER", "cases": []any{"apt-get"}}},
			nodes[1], nodes[2]}
		flow["edges"] = []any{
			object{"from": "start", "to": "os"}, object{"from": "os", "to": "pm", "when": "TRUE"}, object{"from": "os", "to": "end", "when": "FALSE"},
			object{"from": "pm", "to": "log", "when": "CASE:0"}, object{"from": "pm", "to": "end", "when": "DEFAULT"}, object{"from": "log", "to": "end"},
		}
		f.put(t, "update execution_graph_versions set definition_json=?", encode(f.def))
		call := func(action string, input object, status int) object {
			t.Helper()
			return ruleResponse(t, f.call(t, "POST", "projects/"+f.project+"/execution-graph/flows/start/"+action, input, nil), status)
		}
		input := object{"version": 1}
		preview := call("preview", input, 201)
		if at(preview, "simplified", "targetFacts", "PACKAGE_MANAGER") != "apt-get" || at(preview, "simplified", "targetFacts", "OS") != "debian" || at(findObject(items(preview["nodes"]), "nodeId", "log"), "selected") != true {
			t.Fatal(preview)
		}
		run := object{"version": 1, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": "facts"}
		reply.Store("os=rocky\ndnf=available\nprobeComplete=1\n")
		call("run", run, 409)
		f.count(t, "execution_flow_runs", 0)
		reply.Store(linux)
		created := call("run", run, 201)
		if created["status"] != "SUCCESS" || at(findObject(items(created["nodes"]), "nodeId", "log"), "status") != "SUCCESS" {
			t.Fatal(created)
		}
		reply.Store("os=private-host=secret\n")
		if retry := call("run", run, 201); retry["id"] != created["id"] || calls.Load() != 3 {
			t.Fatal("replay touched the remote")
		}
		failure := f.call(t, "POST", "projects/"+f.project+"/execution-graph/flows/start/preview", input, nil)
		if failure.Code != 400 || !strings.Contains(failure.Body.String(), "BUILD_TARGET") || strings.Contains(failure.Body.String(), "private-host") {
			t.Fatal(failure.Body.String())
		}
		reply.Store("os=debian\nprobeComplete=1\n")
		fallback := call("preview", input, 201)
		if at(findObject(items(fallback["nodes"]), "nodeId", "log"), "selected") != false {
			t.Fatal("missing package manager did not take default")
		}
		batch := call("preview-targets", input, 201)
		if len(items(batch["targets"])) != 1 || at(items(batch["targets"])[0], "preview", "simplified", "targetFacts", "OS") != "debian" {
			t.Fatal(batch)
		}
		receipt := call("run-targets", object{"version": 1, "expectedConfigurationHash": batch["configurationHash"], "idempotencyKey": "facts-batch"}, 201)
		// A failed member must receive a fresh server probe at preview and again
		// at retry. Replaying the accepted retry must not attempt another probe.
		member := field(obj(items(receipt["runs"])[0]), "runId")
		f.put(t, "update execution_flow_runs set status='FAILED' where id=?", member)
		path := "projects/" + f.project + "/execution-graph/batches/" + field(receipt, "batchId") + "/members/" + member + "/"
		retryPreview := ruleResponse(t, f.call(t, "POST", path+"preview-retry", object{}, nil), 201)
		retryBody := object{"expectedConfigurationHash": retryPreview["configurationHash"]}
		reply.Store(linux)
		ruleResponse(t, f.call(t, "POST", path+"retry", retryBody, nil), 409)
		reply.Store("os=debian\nprobeComplete=1\n")
		accepted := ruleResponse(t, f.call(t, "POST", path+"retry", retryBody, nil), 201)
		before := calls.Load()
		duplicate := ruleResponse(t, f.call(t, "POST", path+"retry", retryBody, nil), 201)
		if accepted["runId"] != duplicate["runId"] || before != calls.Load() {
			t.Fatal("retried a completed member twice")
		}

		trigger := object{"name": "Auto decisions", "kind": "API", "flowId": "start", "version": 1, "enabled": true}
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "")
		f.post(t, "", trigger, 403)
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "API")
		f.post(t, "", trigger, 403)
		f.put(t, "update servers set automatic_execution_credential_nonce=?", key.Nonce)
		id := field(f.post(t, "", trigger, 201), "id")
		f.put(t, "update servers set automatic_execution_credential_nonce=null")
		if out := f.post(t, "/"+id+"/invoke", object{"eventId": "denied"}, 202); out["status"] != "REJECTED" || calls.Load() != before {
			t.Fatal("unauthorized probe", out)
		}
		f.put(t, "update servers set automatic_execution_credential_nonce=?", key.Nonce)
		// A layout-only edit to the published version must not invalidate
		// the reviewed decision or require granting access all over again.
		obj(items(flow["nodes"])[1])["position"] = object{"x": 25, "y": 44}
		f.put(t, "update execution_graph_versions set definition_json=?", encode(f.def))
		if out := f.post(t, "/"+id+"/invoke", object{"eventId": "allowed"}, 202); out["status"] != "QUEUED" || calls.Load() != before+1 {
			t.Fatal(out)
		}
	})
}

func TestNoTargetProbeForUnselectedCondition(t *testing.T) {
	flow := object{"id": "start", "model": "FLOW_V2", "nodes": []any{
		object{"id": "start", "type": "START"},
		object{"id": "mode", "type": "CONDITION", "condition": object{"value": "deploy"}},
		object{"id": "os", "type": "CONDITION", "condition": object{"targetFact": "OS", "value": "ubuntu"}},
		object{"id": "end", "type": "END"},
	}, "edges": []any{
		object{"from": "start", "to": "mode"}, object{"from": "mode", "to": "os", "when": "TRUE"}, object{"from": "mode", "to": "end", "when": "FALSE"},
		object{"from": "os", "to": "end", "when": "TRUE"}, object{"from": "os", "to": "end", "when": "FALSE"},
	}}
	_, missing, err := selectWithTargetFacts(graphStart{}, flow, object{}, object{"inputs": object{"value": "skip"}, "simplified": object{}})
	if err != nil || missing != "" {
		t.Fatalf("unselected fact requires probing: %v", err)
	}
}
