package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func (f *nodeFixture) grantAccount(id, role string, projects ...string) string {
	f.t.Helper()
	token := tokenHash(id)
	f.put(f.t, "insert into users(id,username,password_hash,role,created_at,updated_at)values(?,?,'x',?,1,1)", id, id, role)
	f.put(f.t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at)values(?,?,?,?,1)", id, id, tokenHash(token), now()+600000)
	f.put(f.t, "insert into system_settings(key,value_json,updated_at)values(?,?,1)", resourceUserPrefix+id, encode(resourceScope{Restricted: true, ProjectIDs: projects, Revision: uuid.NewString()}))
	return token
}
func grantsURL(project string) string { return "projects/" + project + "/resources/grants" }
func (f *nodeFixture) issueProjectGrant(project string, terms grantTerms) string {
	f.t.Helper()
	path := grantsURL(project)
	o := object{"terms": terms}
	preview := obj(f.api("POST", path+"/preview", o, 200))
	o["stamp"] = preview["stamp"]
	return path + "/" + field(f.create(path, o), "id")
}
func manualGrant(user, node string) grantTerms {
	return grantTerms{Subject: user, Ref: newResourceRef("NODE", node), Capability: nodeCapabilityRef{"power.set", 1}, Purpose: "CONTROL", Parameters: map[string][]any{"on": {true}}}
}
func (f *nodeFixture) grantAction(path string, input object) string {
	f.t.Helper()
	preview := obj(f.api("POST", path+"/actions/preview", input, 200))
	return field(f.create(path+"/actions/execute", confirmAction(preview)), "taskId")
}

func TestProjectResourceGrants(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		a, b := f.project, uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at)values(?,'other','other','u',0,0)", b)
		root := f.token
		operator := f.grantAccount("operator", "OPERATOR", a, b)
		viewer := f.grantAccount("viewer", "VIEWER", a, b)
		approver := f.grantAccount("approver", "OPERATOR", b)
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		f.devicePost("nodes/"+f.s+"/reports", token, climateMessage("one", now(), 24, 65), 200)
		temp := grantTerms{Subject: "viewer", Ref: newResourceRef("NODE", f.s), Capability: nodeCapabilityRef{"climate.report", 1}, Purpose: "READ", Fields: []string{"temperature"}}
		read := f.issueProjectGrant(a, temp)
		ro := manualGrant("operator", f.a)
		ro.Purpose = "READ"
		ro.Parameters = nil
		readOnly := f.issueProjectGrant(a, ro)
		adminPath := grantsURL(b) + "/preview"
		act := manualGrant("operator", f.a)
		act.Approver = "operator"
		f.api("POST", adminPath, object{"terms": act}, 403)
		act.Approver = "u"
		f.api("POST", adminPath, object{"terms": act}, 403)
		act.Approver = "approver"
		control := f.issueProjectGrant(b, act)
		act.Subject = "viewer"
		f.api("POST", adminPath, object{"terms": act}, 403)
		denied := manualGrant("operator", f.a)
		denied.Purpose = "AUTOMATE"
		denied.Entry = "flow"
		denied.Rule = "rule"
		f.api("POST", adminPath, object{"terms": denied}, 403)
		denied.Ref = newResourceRef("NODE", f.server)
		denied.Capability = nodeCapabilityRef{"server.exec", 1}
		f.api("POST", adminPath, object{"terms": denied}, 403)
		f.token = viewer
		data := f.get(read + "/data")
		if p := obj(obj(items(data["items"])[0])["properties"]); len(p) != 1 || at(p, "temperature", "quality") != "GOOD" || at(p, "temperature", "messageId") != nil {
			t.Fatal(p)
		}
		if v := obj(obj(items(data["items"])[0])["data"]); len(v) != 1 || v["temperature"] != float64(24) {
			t.Fatal(data)
		}
		f.api("GET", strings.Replace(read, a, b, 1)+"/data", nil, 403)
		f.api("GET", "nodes/"+f.s+"/reports", nil, 403)
		f.api("GET", readOnly+"/data", nil, 403)
		input := powerAction(object{"nodeId": f.a})
		f.api("POST", control+"/actions/preview", input, 403)
		f.api("POST", "ai/chat", object{"input": "power.set"}, 403)
		f.token = operator
		for _, path := range []string{readOnly + "/actions/preview", control + "/actions/preview", nodePreviewPath} {
			f.api("POST", path, input, 403)
		}
		f.api("POST", control+"/approve", object{"expectedRevision": 1}, 403)
		f.token = approver
		f.api("POST", control+"/approve", object{"expectedRevision": 1}, 200)
		f.api("POST", control+"/actions/preview", input, 403)
		f.token = operator
		for _, p := range []string{a, b} {
			base := "projects/" + p + "/resources"
			v := f.get(base + "/search?q=机柜")
			if len(items(v["items"])) != 1 || strings.Contains(encode(v), f.b) || strings.Contains(encode(v), "related") {
				t.Fatal(v)
			}
			row := obj(items(v["items"])[0])
			cap := items(row["capabilities"])[0]
			if at(cap, "canControl") != (p == b) {
				t.Fatal(row)
			}
			resolved := obj(f.api("POST", base+"/resolve", object{"refs": []resourceRef{newResourceRef("NODE", f.a), newResourceRef("NODE", f.b)}}, 200))
			if r := obj(items(resolved["items"])[1]); r["status"] != "UNAVAILABLE" || r["name"] != nil {
				t.Fatal(r)
			}
		}
		f.api("POST", strings.Replace(control, b, a, 1)+"/actions/preview", input, 403)
		f.api("POST", control+"/actions/preview", powerAction(object{"nodeId": f.b}), 403)
		off := powerAction(object{"nodeId": f.a})
		obj(off["parameters"])["on"] = false
		f.api("POST", control+"/actions/preview", off, 403)
		obj(off["capability"])["version"] = 2
		f.api("POST", control+"/actions/preview", off, 403)
		f.api("GET", control+"/data", nil, 403)
		calls := f.peer(func(object) string { return "SUCCESS" })
		task := f.grantAction(control, input)
		f.api("GET", "tasks/"+task, nil, 403)
		f.token = root
		stop := f.worker()
		f.waitDeviceStatus(task, "SUCCESS")
		stop()
		if calls.Load() != 1 {
			t.Fatal(calls.Load())
		}
		f.count(t, "project_grant_usage where task_id=? and source='MANUAL' and publisher_id='u' and subject_id='operator'", 1, task)
		resultRead := f.issueProjectGrant(b, ro)
		f.token = operator
		if len(items(f.get(readOnly + "/data")["items"])) != 0 || len(items(f.get(resultRead + "/data")["items"])) != 1 {
			t.Fatal("action results escaped project")
		}
		if got := f.get(control + "/tasks/" + task); got["status"] != "SUCCESS" || strings.Contains(encode(got), "parameters") {
			t.Fatal(got)
		}
		f.token = root
		f.api("POST", control+"/revoke", object{"expectedRevision": 1}, 409)
		f.api("POST", control+"/revoke", object{"expectedRevision": 2}, 200)
		f.token = operator
		f.api("GET", control+"/tasks/"+task, nil, 403)
		f.api("POST", control+"/actions/retry-preview", object{"sourceTaskId": task, "nodeIds": []string{f.a}}, 403)
		f.api("POST", control+"/actions/preview", input, 403)
		f.count(t, "audit_logs where action='project.grant.revoke'", 1)
	})
}
func TestProjectGrantQueue(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		root := f.token
		op := f.grantAccount("operator", "OPERATOR", f.project)
		calls := f.peer(func(object) string { return "ACCEPTED" })
		for _, kind := range []string{"disabled", "rotate", "revoke", "after-send"} {
			path := f.issueProjectGrant(f.project, manualGrant("operator", f.a))
			f.token = op
			task := f.grantAction(path, powerAction(object{"nodeId": f.a}))
			f.token = root
			switch kind {
			case "disabled":
				f.put(t, "update users set status='DISABLED' where id='operator'")
			case "rotate":
				f.ga = f.identity(f.a, "power.set", "RECEIPT", "ROTATE")
			case "revoke":
				f.api("POST", path+"/revoke", object{"expectedRevision": 1}, 200)
			}
			stop := f.worker()
			if kind == "after-send" {
				operation := f.op(task, f.a)
				f.waitOperation(operation, "ACCEPTED")
				f.api("POST", path+"/revoke", object{"expectedRevision": 1}, 200)
				f.devicePost("node-actions/"+operation+"/receipt", f.ga, f.callback(f.a, "SUCCESS"), 200)
				f.waitDeviceStatus(task, "SUCCESS")
				f.count(t, "node_receipt_evidence where operation_id=?", 1, operation)
			} else {
				f.waitDeviceStatus(task, "FAILED")
				f.count(t, "node_action_targets where sent_at is null and task_id=?", 1, task)
				if calls.Load() != 0 {
					t.Fatal(kind, "delivered")
				}
			}
			stop()
			f.put(t, "update users set status='ACTIVE' where id='operator'")
		}
		if calls.Load() != 1 {
			t.Fatal(calls.Load())
		}
	})
}

func TestProjectGrantRevision(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		root := f.token
		op := f.grantAccount("operator", "OPERATOR", f.project)
		g := manualGrant("operator", f.a)
		g.Ref = newResourceRef("NODE_GROUP", field(f.rack, "id"))
		path := f.issueProjectGrant(f.project, g)
		f.token = op
		first := obj(f.api("POST", path+"/actions/preview", f.whole(), 200))
		f.api("POST", path+"/actions/preview", powerAction(object{"nodeId": f.a}), 403)
		f.token = root
		url := grantsURL(f.project)
		o := object{"replaceId": strings.TrimPrefix(path, url+"/"), "expectedRevision": 1, "terms": g}
		o["stamp"] = obj(f.api("POST", url+"/preview", o, 200))["stamp"]
		successor := url + "/" + field(f.create(url, o), "id")
		f.api("POST", url, o, 409)
		f.token = op
		f.api("POST", path+"/actions/execute", confirmAction(first), 403)
		f.api("POST", successor+"/actions/execute", confirmAction(first), 403)
		f.api("POST", successor+"/actions/preview", f.whole(), 200)
		f.put(t, "update server_groups set member_revision=member_revision+1 where id=?", g.Ref.ID)
		f.api("POST", successor+"/actions/preview", f.whole(), 403)
		f.count(t, "tasks", 0)
		f.count(t, "audit_logs where action='project.grant.replace'", 1)
		f.token = root
		direct := f.issueProjectGrant(f.project, manualGrant("operator", f.a))
		f.token = op
		f.put(t, "update users set updated_at=updated_at+1 where id='operator'")
		f.api("POST", direct+"/actions/preview", powerAction(object{"nodeId": f.a}), 403)
	})
}

func TestProjectRulePermit(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.registerTestEndpoint("test", "DISPATCH", "RECEIPT")
		op := f.grantAccount("runner", "OPERATOR", f.project)
		approve := f.grantAccount("reviewer", "OPERATOR", f.project)
		c := nodeActionDef("light.auto", nodeOnField())
		c["policy"] = object{"approval": "INDEPENDENT", "automation": true}
		f.create("node-capabilities", c)
		f.create("node-types", object{"id": "light", "name": "light", "categoryId": "iot", "state": "PUBLISHED", "defaults": []object{nodeRef("light.auto")}})
		lamp := f.device("light", "A")
		f.bindChannels(lamp, "light.auto", controlChannels("test", "lamp")...)
		g := manualGrant("runner", lamp)
		g.Capability.ID = "light.auto"
		g.Purpose = "AUTOMATE"
		g.Rule = "r1"
		g.Entry = "turn-on"
		f.api("POST", grantsURL(f.project)+"/preview", object{"terms": g}, 403)
		g.Approver = "reviewer"
		path := f.issueProjectGrant(f.project, g)
		id := strings.TrimPrefix(path, grantsURL(f.project)+"/")
		input := actionInput(object{"nodeId": lamp}, "light.auto", object{"on": true})
		f.api("POST", nodePreviewPath, input, 403)
		f.token = approve
		f.api("POST", path+"/approve", object{"expectedRevision": 1}, 200)
		f.token = op
		f.api("POST", path+"/actions/preview", input, 403)
		for _, bad := range [][2]string{{"r2", "turn-on"}, {"r1", "turn-off"}} {
			if _, err := f.q.rulePermit(f.project, id, bad[0], bad[1], 2); err == nil {
				t.Fatal("accepted wrong event context")
			}
		}
		if _, err := f.q.rulePermit(f.project, id, g.Rule, g.Entry, 1); err == nil {
			t.Fatal("accepted old revision")
		}
		req, e := f.q.rulePermit(f.project, id, g.Rule, g.Entry, 2)
		if e != nil {
			t.Fatal(e)
		}
		obj(input["capability"])["version"] = float64(1)
		intent, e := parseActionIntent(input)
		if e != nil {
			t.Fatal(e)
		}
		p, e := req.planNodeAction(intent)
		if e != nil || p.Actor != "runner" || p.Permit == nil || p.Permit.Publisher != "u" || p.Permit.Source != "RULE" {
			t.Fatal(e, p.Permit)
		}
		intent.Parameters["on"] = false
		if _, e = req.planNodeAction(intent); e == nil {
			t.Fatal("parameters widened")
		}
		intent.Capability = nodeCapabilityRef{"server.exec", 1}
		intent.NodeID = f.server
		if _, e = req.planNodeAction(intent); e == nil {
			t.Fatal("device permit authorized SSH")
		}
	})
}
