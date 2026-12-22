package control

import (
	"github.com/google/uuid"
	"strings"
	"testing"
)

func (f *nodeFixture) scenePath() string { return "projects/" + f.project + "/workspace/scenes" }
func (f *nodeFixture) scenePreview(spec sceneSpec, rev, status int) object {
	f.t.Helper()
	return obj(f.api("POST", f.scenePath()+"/preview", object{"spec": spec, "expectedRevision": rev}, status))
}
func (f *nodeFixture) configureScenes(spec sceneSpec, rev int) object {
	f.t.Helper()
	impact := f.scenePreview(spec, rev, 200)
	return obj(f.api("PUT", f.scenePath(), object{"spec": spec, "expectedRevision": rev, "expectedImpact": impact["impact"]}, 200))
}
func fixtureGrantID(url string) string { return url[strings.LastIndex(url, "/")+1:] }
func (f *nodeFixture) sceneActionBinding(node, group, rule string) sceneBinding {
	f.t.Helper()
	terms := manualGrant("u", node)
	if group != "" {
		terms.Ref = newResourceRef("NODE_GROUP", group)
	}
	if rule != "" {
		terms.Rule = rule
		terms.Entry = "start"
		terms.Purpose = "AUTOMATE"
	}
	return sceneBinding{Node: node, Group: group, Grants: []string{fixtureGrantID(f.issueProjectGrant(f.project, terms))}}
}
func scenePower(id string, n int, op string) sceneRole {
	return sceneRole{ID: id, Name: id, Kind: "NODE", Operations: []string{op}, Min: n, Max: n, Capability: nodeCapabilityRef{"power.set", 1}, Inputs: map[string]string{"on": "boolean"}}
}
func rolePower(id string) object {
	cfg := powerAction(nil)
	delete(cfg, "target")
	cfg["roleId"], cfg["timeoutSeconds"] = id, 90
	return cfg
}
func testRoom(id string, bindings map[string]sceneBinding) sceneInstance {
	return sceneInstance{id, "房间 " + id, []string{"u"}, bindings}
}
func TestProjectSceneManual(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		calls := f.peer(func(object) string { return "SUCCESS" })
		role := scenePower("ac", 1, "CONTROL")
		room := testRoom("101", map[string]sceneBinding{"ac": f.sceneActionBinding(f.a, "", "")})
		spec := sceneSpec{[]sceneRole{role}, []sceneInstance{room}}
		spec.Instances[0] = testRoom("101", map[string]sceneBinding{})
		f.scenePreview(spec, 0, 400)
		spec.Instances[0] = testRoom("101", map[string]sceneBinding{"ac": f.sceneActionBinding("", field(f.rack, "id"), "")})
		f.scenePreview(spec, 0, 409)
		spec.Instances[0] = room
		spec.Roles[0].Capability.Version = 2
		f.scenePreview(spec, 0, 409)
		spec.Roles[0] = role
		spec.Roles[0].Inputs = map[string]string{"on": "text"}
		f.scenePreview(spec, 0, 400)
		spec.Roles[0] = role
		another := f.resourceProject("foreign")
		outside := room
		outside.Bindings = map[string]sceneBinding{"ac": {Node: f.a, Grants: []string{fixtureGrantID(f.issueProjectGrant(another, manualGrant("u", f.a)))}}}
		spec.Instances[0] = outside
		f.scenePreview(spec, 0, 403)
		spec.Instances[0] = room
		config := f.configureScenes(spec, 0)
		if at(config, "revisions", "101") != float64(1) {
			t.Fatal(config)
		}
		f.scenePreview(spec, 0, 409)
		g.publish(actionCanvas(rolePower("ac")))
		path := "/flows/start/"
		g.request("POST", path+"preview", object{"version": 2}, 400)
		g.request("POST", path+"preview", object{"version": 2, "inputs": object{"sceneId": "102"}}, 403)
		req := object{"version": 2, "inputs": object{"sceneId": "101"}}
		preview := g.request("POST", path+"preview", req, 201)
		if at(preview, "simplified", "scene", "id") != "101" || !strings.Contains(encode(preview), f.a) {
			t.Fatal(preview)
		}
		f.count(t, "tasks", 0)
		raw := g.run("start", "original", object{"sceneId": "101"})
		task := lampTask(raw)
		if task == "" {
			t.Fatal(raw)
		}
		room.Bindings["ac"] = f.sceneActionBinding(f.b, "", "")
		impact := f.scenePreview(spec, 1, 200)
		if len(items(impact["entries"])) != 1 || len(items(impact["affected"])) != 1 {
			t.Fatal(impact)
		}
		f.configureScenes(spec, 1)
		req["expectedConfigurationHash"], req["idempotencyKey"] = preview["configurationHash"], "stale"
		g.request("POST", path+"run", req, 409)
		stop := f.workerSlots(1)
		f.waitDeviceStatus(task, "FAILED")
		stop()
		if calls.Load() != 0 {
			t.Fatal("old operation was dispatched")
		}
		g.advance(field(raw, "id"))
		next := g.run("start", "new", object{"sceneId": "101"})
		stop = f.workerSlots(1)
		f.waitDeviceStatus(lampTask(next), "SUCCESS")
		stop()
		if done := g.advance(field(next, "id")); done["status"] != "SUCCESS" || !strings.Contains(encode(done), f.b) || calls.Load() != 1 {
			t.Fatal(done["nodes"])
		}
		f.count(t, "execution_graphs where published_version=2", 1)
		f.configureScenes(sceneSpec{Roles: spec.Roles, Instances: []sceneInstance{}}, 2)
		g.request("POST", path+"preview", object{"version": 2, "inputs": object{"sceneId": "101"}}, 403)
	})
}

func TestProjectSceneEnvironment(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		g := f.graph()
		second := uuid.NewString()
		f.put(t, `insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at)
 select ?,'production','127.0.0.2',username,credential_id,host_key_fingerprint,0,0 from servers where id=?`, second, f.server)
		role := sceneRole{ID: "release", Name: "发布目标", Kind: "ENVIRONMENT", Min: 1, Max: 1, Operations: []string{"DEPLOY"}}
		spec := sceneSpec{Roles: []sceneRole{role}}
		for i, srv := range []string{f.server, second} {
			key := []string{"test", "production"}[i]
			env := releaseEnvironment{ID: uuid.NewString(), Name: key, Revision: uuid.NewString(), ProjectID: f.project, FlowIDs: []string{"start"}, ServerIDs: []string{srv}}
			f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceEnvironmentPrefix+env.ID, encode(env))
			spec.Instances = append(spec.Instances, testRoom(key, map[string]sceneBinding{"release": {Environment: env.ID, Server: srv}}))
		}
		f.configureScenes(spec, 0)
		start := graphStep("start", "START", object{"start": object{"execution": object{}, "environmentRoleId": "release"}})
		def := graphCanvas([]any{start, graphStep("log", "LOG", object{"message": "handover"}), graphStep("end", "END")}, []any{edge("start", "log"), edge("log", "end")}, []any{graphEnd("start", "end")})
		g.publish(def)
		preview := func(key string, status int) object {
			return g.request("POST", "/flows/start/preview", object{"version": 2, "inputs": object{"sceneId": key}}, status)
		}
		for i, key := range []string{"test", "production"} {
			p := preview(key, 201)
			if at(p, "simplified", "serverId") != []string{f.server, second}[i] || at(p, "simplified", "scene", "environmentName") != key {
				t.Fatal(p)
			}
		}
		g.request("POST", "/flows/start/preview", object{"version": 2, "inputs": object{"sceneId": "test", "serverIds": []string{second}}}, 400)
		prod := spec.Instances[1].Bindings["release"]
		reviewer := uuid.NewString()
		f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at) values(?,'reviewer','x','ADMIN',1,1)", reviewer)
		reviewToken := randomHex(32)
		f.put(t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at)values(?,?,?,?,1)", uuid.NewString(), reviewer, tokenHash(reviewToken), now()+600000)
		policy := releaseProtection{EnvironmentID: prod.Environment, Revision: uuid.NewString(), ApproverIDs: []string{reviewer}}
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", releaseProtectionPrefix+prod.Environment, encode(policy))
		p := preview("production", 201)
		g.request("POST", "/flows/start/run", object{"version": 2, "idempotencyKey": "blocked", "expectedConfigurationHash": p["configurationHash"], "inputs": object{"sceneId": "production"}}, 403)
		f.count(t, "execution_flow_runs", 0)
		f.count(t, "tasks", 0)
		b := object{"environmentId": prod.Environment, "flowId": "start", "version": 2, "serverId": second, "inputs": object{"sceneId": "production"}}
		allowed := f.get("access/workspace")
		if !strings.Contains(encode(allowed), "房间 production") || strings.Contains(encode(allowed), "grantIds") {
			t.Fatal("invalid workspace choices", allowed)
		}
		plan := obj(f.api("POST", "access/preview", b, 200))
		if plan["protected"] != true || at(plan, "scene", "id") != "production" {
			t.Fatal(plan)
		}
		b["expectedConfigurationHash"], b["idempotencyKey"], b["reason"] = plan["configurationHash"], uuid.NewString(), "场景发布"
		request := f.create("access/approvals", b)
		path := "access/approvals/" + field(request, "id")
		vote := object{"decision": "APPROVE", "comment": "已核对实例目标"}
		f.api("POST", path+"/decision", vote, 403)
		orig := f.token
		f.token = reviewToken
		if !strings.Contains(encode(f.get("access/approvals")), "房间 production") {
			t.Fatal("missing approval scene")
		}
		f.api("POST", path+"/decision", vote, 200)
		f.api("POST", path+"/execute", object{}, 403)
		f.token = orig
		r := f.create(path+"/execute", object{})
		if r["status"] != "SUCCESS" {
			t.Fatal(r)
		}
		f.count(t, "execution_flow_runs", 1)
	})
}

func TestProjectSceneReading(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		grant := f.observationGrant(f.s, "climate.report", "READ", "temperature")
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		role := sceneRole{ID: "temp", Name: "温度计", Kind: "NODE", Min: 1, Max: 1, Capability: nodeCapabilityRef{"climate.report", 1}, Operations: []string{"READ"}, Outputs: map[string]string{"temperature": "number"}}
		inst := testRoom("101", map[string]sceneBinding{"temp": {Node: f.s, Grants: []string{grant}}})
		f.configureScenes(sceneSpec{Roles: []sceneRole{role}, Instances: []sceneInstance{inst}}, 0)
		g.publish(temperatureGraph(object{"roleId": "temp", "field": "temperature", "maxAgeSeconds": 60}))
		f.devicePost("nodes/"+f.s+"/reports", token, climateMessage("heat", now(), 37, 30), 200)
		user := uuid.NewString()
		f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at) values(?,'other','x','OPERATOR',1,1)", user)
		other := randomHex(32)
		f.put(t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at)values(?,?,?,?,1)", uuid.NewString(), user, tokenHash(other), now()+600000)
		root := f.token
		f.token = other
		if len(items(f.get(f.scenePath() + "/available")["instances"])) != 0 {
			t.Fatal("scene names leaked")
		}
		g.request("POST", "/flows/start/preview", object{"version": 2, "inputs": object{"sceneId": "101"}}, 403)
		f.count(t, "execution_flow_runs", 0)
		f.token = root
		v := g.run("start", "temp", object{"sceneId": "101"})
		if v["status"] != "SUCCESS" || at(findObject(items(v["nodes"]), "nodeId", "hot"), "status") != "SUCCESS" {
			t.Fatal(v["nodes"])
		}
	})
}
