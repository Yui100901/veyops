package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

const nodePreviewPath = "node-actions/preview"
const nodeExecutePath = "node-actions/execute"

type actionFixture struct {
	*nodeFixture
	a, b, s, ga, gb string
	gateway, rack   object
}

func newActionFixture(t *testing.T, driver, location string) *actionFixture {
	t.Helper()
	f := newNodeFixture(t, driver, location)
	f.seedDefinitions()
	a, b, s := f.device("plug", "机柜 A"), f.device("plug", "机柜 B"), f.device("sensor", "温度计")
	g := f.registerGateway("机房")
	ga := f.link(a, field(g, "id"), "socket-A")
	gb := f.link(b, field(g, "id"), "socket-B")
	group := f.group("机柜供电", b, a)
	f.q.api.NodeActionReady = func() bool { return true }
	return &actionFixture{f, a, b, s, ga, gb, g, group}
}
func actionInput(target object, capability string, parameters object) object {
	return object{"target": target, "capability": object{"key": capability, "version": 1}, "parameters": parameters}
}
func powerAction(target object) object { return actionInput(target, "power.set", object{"on": true}) }
func (f *actionFixture) whole() object { return powerAction(object{"groupId": f.rack["id"]}) }
func (f *nodeFixture) previewAction(input object) object {
	f.t.Helper()
	v := obj(f.api("POST", nodePreviewPath, input, 200))
	if v["previewId"] == nil || len(items(v["members"])) == 0 || strings.Contains(encode(v), testGatewaySecret) {
		f.t.Fatal("invalid preview")
	}
	return v
}
func confirmAction(preview object) object {
	return object{"previewId": preview["previewId"], "confirmationId": uuid.NewString()}
}
func (f *nodeFixture) submitAction(input object) string {
	f.t.Helper()
	return field(f.create(nodeExecutePath, confirmAction(f.previewAction(input))), "taskId")
}

func TestNodeActionConfirmation(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		p := f.previewAction(f.whole())
		if at(items(p["members"])[0], "id") != f.b || at(items(p["members"])[1], "id") != f.a || at(p, "source", "name") != "机柜供电" || at(p, "parameters", "on") != true {
			t.Fatal(p)
		}
		req := confirmAction(p)
		f.q.api.NodeActionReady = nil
		f.api("POST", nodeExecutePath, req, 503)
		f.count(t, "tasks", 0)
		f.q.api.NodeActionReady = func() bool { return true }
		var wg sync.WaitGroup
		jobs := make(chan string, 12)
		for range cap(jobs) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				w := f.call(t, "POST", nodeExecutePath, req, nil)
				var v object
				if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
					t.Errorf("confirm: %d %s", w.Code, w.Body)
					return
				}
				jobs <- field(obj(v["data"]), "taskId")
			}()
		}
		wg.Wait()
		close(jobs)
		task := <-jobs
		if task == "" {
			t.Fatal("missing task")
		}
		for id := range jobs {
			if id != task {
				t.Fatal("duplicate task")
			}
		}
		f.count(t, "tasks where task_type='NODE_ACTION'", 1)
		f.count(t, "task_targets", 0)
		f.count(t, "node_action_targets where task_id=?", 2, task)
		f.count(t, "node_action_targets where task_id=? and position=0 and node_id=? and node_name='机柜 B' and status='PENDING'", 1, task, f.b)
		f.count(t, "node_action_previews where task_id=? and intent_sealed=''", 1, task)
		f.count(t, "audit_logs where action='node.action.execute'", 1)
		f.count(t, "tasks where payload_json like ? or payload_json like ?", 0, "%"+testGatewaySecret+"%", "%"+f.ga+"%")
		other := f.previewAction(powerAction(object{"nodeId": f.a}))
		f.api("POST", nodeExecutePath, object{"previewId": other["previewId"], "confirmationId": req["confirmationId"]}, 409)
		f.api("POST", nodeExecutePath, confirmAction(p), 409)
		f.api("POST", nodeExecutePath, object{"previewId": p["previewId"], "confirmationId": req["confirmationId"], "parameters": object{"on": false}}, 400)
		single := f.create(nodeExecutePath, confirmAction(other))
		f.count(t, "node_action_targets where task_id=? and node_id=?", 1, single["taskId"], f.a)
		c := f.device("plug", "加入的成员")
		f.patch("node-groups/"+field(f.rack, "id"), object{"name": "机柜供电", "expectedRevision": 1, "nodeIds": []string{f.b, f.a, c}})
		f.count(t, "node_action_targets where node_id=?", 0, c)
		f.put(t, "update node_action_previews set expires_at=0")
		if f.create(nodeExecutePath, req)["taskId"] != task {
			t.Fatal("idempotency lost after expiration")
		}
		f.put(t, "update users set role='VIEWER' where id='u'")
		f.api("POST", nodeExecutePath, req, 403)
		f.api("POST", nodePreviewPath, f.whole(), 403)
		f.put(t, "update users set role='OPERATOR' where id='u'")
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceUserPrefix+"u", encode(resourceScope{Restricted: true, Revision: "rev", RunEnvironmentIDs: []string{"env"}}))
		f.api("POST", nodeExecutePath, req, 403)
		f.api("POST", nodePreviewPath, f.whole(), 403)
		f.api("GET", "tasks/"+task, nil, 403)
		f.count(t, "tasks", 2)
	})
}

func TestNodeActionRevalidation(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		mixed := f.group("一号机房", f.server, f.a, f.b, f.s)
		empty := f.group("空")
		for _, g := range []object{mixed, empty} {
			why := f.api("POST", nodePreviewPath, powerAction(object{"groupId": g["id"]}), 409)
			if at(why, "details", "reason") == nil {
				t.Fatal(why)
			}
		}
		for _, bad := range []object{
			powerAction(object{}), powerAction(object{"nodeId": f.a, "groupId": f.rack["id"]}),
			powerAction(object{"groupId": mixed["id"], "members": []string{f.a}}),
			actionInput(object{"nodeId": f.s}, "climate.report", object{}),
			actionInput(object{"nodeId": f.a}, "power.set", object{"on": "true"}),
			actionInput(object{"nodeId": f.a}, "power.set", object{"on": true, "url": "https://example.org"}),
		} {
			f.api("POST", nodePreviewPath, bad, 400)
		}
		policy := f.whole()
		policy["policy"] = object{"strategy": "PARALLEL", "failurePolicy": "STOP"}
		f.api("POST", nodePreviewPath, policy, 400)
		f.count(t, "node_action_previews", 0)

		groupPath := "node-groups/" + field(f.rack, "id")
		gWrite := func(ids ...string) {
			f.rack = f.patch(groupPath, object{"expectedRevision": f.rack["revision"], "name": "机柜供电", "nodeIds": ids})
		}
		stale := func(change func()) {
			t.Helper()
			req := confirmAction(f.previewAction(f.whole()))
			change()
			v := f.api("POST", nodeExecutePath, req, 409)
			if at(v, "details", "reason") != "PREVIEW_STALE" || len(items(at(v, "details", "changes"))) == 0 {
				t.Fatal(v)
			}
			f.count(t, "tasks", 0)
			f.count(t, "node_action_targets", 0)
		}
		stale(func() { gWrite(f.a, f.b) })
		stale(func() { gWrite(f.a) })
		stale(func() { gWrite(f.b, f.a) })
		stale(func() {
			f.patch("credentials/"+field(f.gateway, "credentialId"), object{"secret": object{"apiKey": "rotated-fixture-key"}})
		})
		stale(func() { f.identity(f.a, "power.set", "RECEIPT", "ROTATE") })
		stale(func() { f.link(f.a, field(f.registerGateway("换绑"), "id"), "socket-A") })
		stale(func() { f.patch("node-capabilities/power.set/1", object{"state": "DISABLED", "expectedRevision": 1}) })
		f.api("POST", nodePreviewPath, f.whole(), 409)
		f.patch("node-capabilities/power.set/1", object{"state": "PUBLISHED", "expectedRevision": 2})
		stale(func() { f.put(t, "update users set role='OPERATOR' where id='u'") })
		req := confirmAction(f.previewAction(f.whole()))
		f.put(t, "update users set role='VIEWER' where id='u'")
		f.api("POST", nodeExecutePath, req, 403)
		f.put(t, "update users set role='OPERATOR',status='DISABLED' where id='u'")
		f.api("POST", nodeExecutePath, req, 401)
		f.count(t, "audit_logs where action='node.access.denied' and details_json like '%node-actions/execute%'", 2)
		f.put(t, "update users set role='ADMIN',status='ACTIVE' where id='u'")
		f.put(t, "update node_action_previews set expires_at=0")
		if why := f.api("POST", nodeExecutePath, req, 409); at(why, "details", "reason") != "PREVIEW_EXPIRED" {
			t.Fatal(why)
		}
		if e := f.q.api.NodePreviewSweep(func(context.Context, *sql.Tx) error { return nil })(t.Context(), now()); e != nil {
			t.Fatal(e)
		}
		f.count(t, "node_action_previews", 0)
		f.count(t, "tasks", 0)

		// Add reporting to the very node in the pending control preview.
		path := "nodes/" + f.a
		f.patch(path, object{"bindings": []object{nodeRef("climate.report")}, "expectedRevision": f.get(path)["revision"]})
		token := f.identity(f.a, "climate.report", "REPORT", "ISSUE")
		req = confirmAction(f.previewAction(f.whole()))
		f.devicePost(path+"/reports", token, climateMessage("still-valid", now(), 23.6, 48), 200)
		f.create(nodeExecutePath, req)
		f.count(t, "node_action_targets", 2)
	})
}

func TestNodeActionSSH(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		second := uuid.NewString()
		f.put(t, `insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at)
 select ?,'Web-02','127.0.0.2',username,credential_id,host_key_fingerprint,0,0 from servers where id=?`, second, f.server)
		group := f.group("Web 集群", second, f.server)
		input := actionInput(object{"groupId": group["id"]}, "server.exec", object{"command": "echo hello-fixture"})
		p := f.previewAction(input)
		if p["taskType"] != "COMMAND" || at(p, "parameters", "timeoutSeconds") != float64(60) {
			t.Fatal(p)
		}
		f.count(t, "node_action_previews where intent_sealed like '%hello-fixture%'", 0)
		f.count(t, "audit_logs where details_json like '%hello-fixture%'", 0)
		req := confirmAction(p)
		result := f.create(nodeExecutePath, req)
		id := field(result, "taskId")
		if f.create(nodeExecutePath, req)["taskId"] != id || result["taskType"] != "COMMAND" {
			t.Fatal(result)
		}
		f.count(t, "tasks where id=? and task_type='COMMAND'", 1, id)
		f.count(t, "task_targets where task_id=?", 2, id)
		f.count(t, "node_action_targets", 0)
		if f.get("tasks/" + id)["type"] != "COMMAND" || findObject(items(f.api("GET", "commands/executions", nil, 200)), "id", id) == nil {
			t.Fatal("missing command history")
		}
		f.runSSHWorker(id, 2)
		f.count(t, "tasks where status='SUCCESS'", 1)
		next := confirmAction(f.previewAction(input))
		f.put(t, "update credentials set nonce='new-key' where type='SSH_PASSWORD'")
		f.api("POST", nodeExecutePath, next, 409)
		f.count(t, "tasks", 1)
		env := obj(f.api("PUT", "access/environments", object{"name": "production", "projectId": f.project, "flowIds": []string{"start"}, "serverIds": []string{f.server}}, 200))
		req = confirmAction(f.previewAction(input))
		reviewer := uuid.NewString()
		f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at) values(?,'reviewer','x','OPERATOR',0,0)", reviewer)
		old := f.token
		f.token = strings.Repeat("d", 64)
		f.put(t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('r',?,?,?,0)", reviewer, tokenHash(f.token), now()+60000)
		f.api("POST", nodeExecutePath, req, 409)
		f.token = old
		f.api("PUT", "access/environments/"+field(env, "id")+"/protection", object{"enabled": true, "revision": "", "environmentRevision": env["revision"], "approverIds": []string{reviewer}}, 200)
		f.api("POST", nodeExecutePath, req, 403)
		f.api("POST", nodePreviewPath, input, 403)
		f.count(t, "tasks", 1)
		f.count(t, "audit_logs where action='node.access.denied'", 2)
	})
}

func TestNodeActionLimitsAndDisable(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		op := object{"id": "power.offAfter", "version": 1, "operation": "relay.delay", "parameters": object{"minutes": "delay"}}
		f.patch("node-gateways/"+field(f.gateway, "id"), object{"expectedRevision": 1, "operations": []object{gatewayOp(), op}})
		for i, id := range []string{f.a, f.b} {
			path := "nodes/" + id
			f.patch(path, object{"expectedRevision": f.get(path)["revision"], "bindings": []object{{"id": "power.offAfter", "version": 1, "limits": object{"minutes": object{"max": 60 - i*30}}}}})
			f.identity(id, "power.offAfter", "RECEIPT", "ISSUE")
		}
		batch := actionInput(object{"groupId": f.rack["id"]}, "power.offAfter", object{"minutes": 31})
		f.api("POST", nodePreviewPath, batch, 400)
		f.previewAction(actionInput(object{"nodeId": f.a}, "power.offAfter", object{"minutes": 31}))
		batch["parameters"] = object{"minutes": 30}
		req := confirmAction(f.previewAction(batch))
		f.identity(f.b, "power.offAfter", "RECEIPT", "DISABLE")
		f.api("POST", nodeExecutePath, req, 409)
		f.api("POST", nodePreviewPath, batch, 409)
		f.count(t, "tasks", 0)
		f.count(t, "node_action_targets", 0)
	})
}
