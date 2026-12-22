package control

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func (f *nodeFixture) device(kind, name string) string {
	f.t.Helper()
	return field(f.create("nodes", object{"typeId": kind, "typeVersion": 1, "name": name, "tags": []string{"机房", "A"}}), "id")
}
func TestNodeInstances(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		a, b := f.device("plug", "插座 A"), f.device("plug", "插座 B")
		sensor := f.device("sensor", "温湿度计")
		f.count(t, "servers where id in (?,?,?)", 0, a, b, sensor)
		f.api("POST", "servers/"+sensor+"/test", object{}, 404)
		f.api("GET", "servers/"+sensor, nil, 404)
		f.api("POST", "commands/preview", object{"serverIds": []string{sensor}}, 400)
		if w := f.call(t, "GET", "app-transfers/servers/"+sensor+"/containers", nil, nil); w.Code != 400 && w.Code != 404 {
			t.Fatal(w.Code, w.Body)
		}
		path := "nodes/" + a
		invalid := []object{
			{"typeId": "server"}, {"properties": object{"model": "invalid"}}, {"properties": object{"surprise": 1}}, {"server": object{"host": "invalid"}},
			{"bindings": []object{nodeRef("server.exec")}}, {"bindings": []object{{"id": "power.offAfter", "version": 1, "limits": object{"minutes": object{"max": 61}}}}},
		}
		for _, bad := range invalid {
			bad["expectedRevision"] = 1
			f.api("PATCH", path, bad, 400)
		}
		before := f.get(path)
		if before["revision"] != float64(1) || at(before, "properties", "model") != "A" || len(items(before["bindings"])) != 1 || at(items(before["bindings"])[0], "reason") != "NOT_CONFIGURED" {
			t.Fatal(before)
		}
		change := object{"id": "power.offAfter", "version": 1, "limits": object{"minutes": object{"max": 30}}}
		after := f.patch(path, object{"expectedRevision": 1, "bindings": []object{change}})
		if len(items(after["bindings"])) != 2 || len(items(f.get("nodes/" + b)["bindings"])) != 1 || at(items(after["bindings"])[0], "source") != "INSTANCE" {
			t.Fatal(after)
		}
		f.api("PATCH", path, object{"expectedRevision": 1, "name": "旧页面"}, 409)
		for _, filter := range []string{"?categoryId=iot&typeId=plug&tag=A&tag=机房&groupId=ungrouped&q=插座", "?typeId=plug&state=ACTIVE&page=2&pageSize=1"} {
			page := f.get("nodes" + filter)
			if page["total"] != float64(2) || len(items(page["items"])) != int(page["pageSize"].(float64)) && len(items(page["items"])) != 2 {
				t.Fatal(page)
			}
		}
		if v := f.get("nodes?categoryId=compute&typeId=plug"); v["total"] != float64(0) {
			t.Fatal(v)
		}
		f.create("node-types", object{"id": "plug", "version": 2, "state": "PUBLISHED", "defaults": []object{nodeRef("power.set"), nodeRef("power.offAfter")}, "fields": []object{{"key": "zone", "label": "区域", "type": "text", "required": true}}})
		old := "nodes/" + b
		upgrade := object{"expectedRevision": 1, "typeVersion": 2}
		plan := f.api("POST", old+"/upgrade-preview", upgrade, 200)
		f.api("PATCH", old, upgrade, 409)
		upgrade["upgradeHash"] = at(plan, "upgradeHash")
		f.api("PATCH", old, upgrade, 400)
		if n := f.get(old); n["typeVersion"] != float64(1) || len(items(n["bindings"])) != 1 {
			t.Fatal(n)
		}
		upgrade["properties"] = object{"zone": "机房"}
		if n := f.patch(old, upgrade); n["typeVersion"] != float64(2) || len(items(n["bindings"])) != 2 {
			t.Fatal(n)
		}
		f.patch("node-types/plug/1", object{"state": "DISABLED", "expectedRevision": 1})
		f.api("POST", "nodes", object{"typeId": "plug", "typeVersion": 1, "name": "旧类型"}, 409)
		f.create("node-types", object{"id": "broker", "name": "消息通道", "categoryId": "business", "state": "PUBLISHED", "fields": []object{{"key": "credential", "label": "凭据", "type": "credential", "required": true}}})
		custom := object{"typeId": "broker", "typeVersion": 1, "name": "通知", "properties": object{"credential": uuid.NewString()}}
		f.api("POST", "nodes", custom, 400)
		cred := f.create("credentials", object{"type": "API_KEY", "name": "通知用", "secret": object{"apiKey": "fixture-value"}})
		custom["properties"] = object{"credential": cred["id"]}
		node := f.create("nodes", custom)
		f.api("DELETE", "credentials/"+field(cred, "id"), nil, 409)
		f.put(t, "update users set role='VIEWER'")
		if v := f.get("nodes/" + field(node, "id")); at(v, "properties", "credential") != nil {
			t.Fatal(v)
		}
		f.put(t, "update users set role='ADMIN'")
		group := uuid.NewString()
		f.put(t, "insert into server_groups(id,name,created_at) values(?,'供电',0)", group)
		f.put(t, "insert into node_group_members(group_id,node_id,created_at) values(?,?,0)", group, a)
		paused := f.patch(path, object{"expectedRevision": 2, "state": "PAUSED"})
		if paused["state"] != "PAUSED" || len(items(paused["groups"])) != 1 || at(items(paused["bindings"])[0], "reason") != "NODE_INACTIVE" {
			t.Fatal(paused)
		}
		f.patch(path, object{"expectedRevision": 3, "state": "ACTIVE"})
		f.api("DELETE", path+"?expectedRevision=3", nil, 409)
		f.api("DELETE", path+"?expectedRevision=4", nil, 200)
		if n := f.get(path); n["state"] != "REMOVED" || len(items(n["groups"])) != 0 {
			t.Fatal(n)
		}
		f.count(t, "server_groups where id=? and member_revision=2", 1, group)
		f.count(t, "audit_logs where resource_id=? and action in ('node.create','node.pause','node.resume','node.remove')", 4, a)
		f.count(t, "audit_logs where details_json like '%fixture-value%'", 0)
	})
}

func TestNodeServerCompatibility(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		credential := field(f.get("servers/"+f.server), "credentialId")
		ssh := object{"name": "Web 01", "host": "server.fixture", "port": 2222, "username": "user", "credentialId": credential, "hostKeyFingerprint": strings.Repeat("a", 64)}
		server := f.create("servers", ssh)
		id := field(server, "id")
		path := "nodes/" + id
		n := f.get(path)
		if n["typeId"] != "server" || n["id"] != id || at(items(n["bindings"])[0], "ready") != true {
			t.Fatal(n)
		}
		f.patch(path, object{"expectedRevision": 1, "tags": []string{"prod"}})
		if v := f.get("servers/" + id); items(v["tags"])[0] != "prod" {
			t.Fatal(v)
		}
		f.api("PATCH", path, object{"expectedRevision": 2, "server": object{"host": "new.fixture"}}, 400)
		f.patch("servers/"+id+"/automatic-execution", object{"enabled": true})
		f.api("PATCH", path, object{"expectedRevision": 2, "description": "stale"}, 409)
		f.patch(path, object{"expectedRevision": 3, "state": "PAUSED"})
		f.api("POST", "commands/preview", object{"serverIds": []string{id}}, 400)
		f.patch("credentials/"+credential, object{"secret": object{"password": "fixture-rotation"}})
		paused := f.get(path)
		if paused["state"] != "PAUSED" || at(paused, "server", "automaticExecutionEnabled") != false {
			t.Fatal(paused)
		}
		resumed := f.patch(path, object{"expectedRevision": paused["revision"], "state": "ACTIVE"})
		if at(resumed, "server", "active") != true || at(resumed, "server", "hostKeyFingerprint") != ssh["hostKeyFingerprint"] {
			t.Fatal(resumed)
		}
		delete(ssh, "name")
		created := f.create("nodes", object{"typeId": "server", "name": "Web 02", "typeVersion": 1, "server": ssh})
		f.get("servers/" + field(created, "id"))
		f.put(t, "insert into tasks(id,task_type,created_by,payload_json,created_at,updated_at) values('pending','COMMAND','u','{}',0,0)")
		f.put(t, "insert into task_targets(id,task_id,server_id,server_name_snapshot,host_snapshot) values('t','pending',?,'previous','original')", id)
		url := fmt.Sprintf("%s?expectedRevision=%.0f", path, resumed["revision"])
		f.api("DELETE", url, nil, 409)
		f.put(t, "update tasks set status='SUCCESS' where id='pending'")
		f.api("DELETE", url, nil, 200)
		f.count(t, "task_targets where server_id=? and server_name_snapshot='previous'", 1, id)
		f.count(t, "nodes where state='REMOVED' and id=?", 1, id)
		f.api("DELETE", "nodes/"+f.server+"?expectedRevision=1", nil, 409)
	})
}

func TestNodeEditRace(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		id := f.device("plug", "A")
		var wg sync.WaitGroup
		responses := make(chan int, 2)
		other := *f.ruleFixture
		other.token = strings.Repeat("d", 64)
		f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at) values('other','second','x','ADMIN',0,0)")
		f.put(t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s2','other',?,?,0)", tokenHash(other.token), now()+600000)
		for name, actor := range map[string]*ruleFixture{"修改一": f.ruleFixture, "修改二": &other} {
			wg.Go(func() {
				responses <- actor.call(t, "PATCH", "nodes/"+id, object{"expectedRevision": 1, "name": name}, nil).Code
			})
		}
		wg.Wait()
		a, b := <-responses, <-responses
		if !(a == 200 && b == 409 || a == 409 && b == 200) {
			t.Fatalf("race: %d %d", a, b)
		}
		f.count(t, "nodes where id=? and revision=2", 1, id)
	})
}
