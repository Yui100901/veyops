package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/catalog"
	"github.com/google/uuid"
)

func (f *nodeFixture) legacyGroupReference(group string) (string, string) {
	t := f.t
	t.Helper()
	env, service := uuid.NewString(), uuid.NewString()
	f.put(t, "insert into environments(id,project_id,name,slug,created_at,updated_at,default_target_selection_json) values(?,?,'发布','stage',0,0,?)", env, f.project, encode(object{"groupIds": []string{group}}))
	f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'服务','web',0,0)", service, f.project)
	f.put(t, "insert into service_environment_configs(id,service_id,environment_id,created_at,updated_at,target_selection_json) values(?,?,?,0,0,?)", uuid.NewString(), service, env, encode(object{"groupIds": []string{group}, "serverIds": []string{f.server}}))
	return env, service
}

func TestNodeLegacyPaths(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		sensor := f.device("sensor", "温度")
		web := f.group("Web", f.server)
		id := field(web, "id")
		resolve := "server-groups/" + id + "/resolve"
		if v := f.api("POST", resolve, object{"expectedMemberRevision": 1}, 200); encode(at(v, "serverIds")) != encode([]string{f.server}) {
			t.Fatal(v)
		}
		scope := object{"scopeType": "GROUP", "scopeId": id}
		previous := f.create("maintenance-windows/preview", scope)
		old := f.create("commands/preview", object{"groupIds": []string{id}})
		f.patch("node-groups/"+id, object{"expectedRevision": 1, "name": "混合机房", "nodeIds": []string{sensor, f.server}})
		env, service := f.legacyGroupReference(id)
		f.api("POST", resolve, object{"expectedMemberRevision": 1}, 409)
		for _, selection := range []object{
			{"groupIds": []string{id}},
			{"serverIds": []string{f.server}, "groupIds": []string{id}},
			{"projectIds": []string{f.project}},
			{"environmentIds": []string{env}},
		} {
			f.api("POST", "commands/preview", selection, 400)
			selection["confirmed"] = true
			selection["command"] = "true"
			selection["expectedTargetHash"] = old["targetHash"]
			f.api("POST", "commands/execute", selection, 400)
		}
		f.put(t, "update service_environment_configs set target_selection_json=null where service_id=?", service)
		f.api("POST", "commands/preview", object{"environmentIds": []string{env}, "serverIds": []string{f.server}}, 400)
		op := f.create("operation-plans", object{"name": "检查", "steps": []object{{"name": "运行", "command": "true"}}})
		f.api("POST", "operation-plans/"+field(op, "id")+"/preview", object{"groupIds": []string{id}, "confirmed": true, "version": 1}, 400)
		f.api("POST", "config-files/previews", object{"path": "/etc/fixture.conf", "groupId": id, "validation": "NONE", "sensitive": false, "content": "fixture"}, 400)
		f.api("POST", "configuration-inspections", object{"groupId": id}, 400)
		f.api("POST", "configuration-inspections", object{"groupId": id, "serverIds": []string{f.server, uuid.NewString()}}, 400)
		f.api("POST", "maintenance-windows/preview", scope, 400)
		scope["revision"] = previous["revision"]
		scope["startsAt"] = now()
		scope["endsAt"] = now() + 60000
		scope["reason"] = "计划维护"
		f.api("POST", "maintenance-windows", scope, 400)
		if _, err := f.q.versionCheckTargets(f.project, service, object{"target_selection_json": encode(object{"groupIds": []string{id}})}); err == nil {
			t.Fatal("mixed version check")
		}
		search, err := (catalog.Reader{Store: f.q.api.Database}).Search(t.Context(), "混合机房", "SERVER_GROUP")
		if err != nil || strings.Contains(encode(search), id) {
			t.Fatalf("legacy search projected mixed group: %s %v", encode(search), err)
		}
		refs, err := f.q.targetReferences("SERVER_GROUP", id, false)
		if err != nil || !strings.Contains(encode(refs), "blockedReason") {
			t.Fatal(refs, err)
		}
		via, err := f.q.targetReferences("SERVER", f.server, false)
		if err != nil || strings.Contains(encode(via), id) {
			t.Fatal(via, err)
		}
		for _, table := range []string{"tasks", "config_file_previews", "configuration_inspections", "maintenance_windows"} {
			f.count(t, table, 0)
		}
		f.create("commands/preview", object{"serverIds": []string{f.server}})
		f.create("commands/execute", object{"serverIds": []string{f.server}, "confirmed": true, "command": "true"})
		f.count(t, "tasks", 1)
	})
}
func TestNodeFixedSelection(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		id := field(f.group("整组", f.server), "id")
		path := "server-groups/" + id + "/resolve"
		f.api("POST", path, object{"expectedMemberRevision": 1, "serverIds": []string{}}, 400)
		f.patch("node-groups/"+id, object{"expectedRevision": 1, "name": "整组", "nodeIds": []string{}})
		f.patch("node-groups/"+id, object{"expectedRevision": 2, "name": "整组", "nodeIds": []string{f.server}})
		f.api("POST", path, object{"expectedMemberRevision": 1}, 409)
		f.api("POST", path, object{"expectedMemberRevision": 3}, 200)
		f.patch("nodes/"+f.server, object{"expectedRevision": 1, "state": "PAUSED"})
		f.api("POST", path, object{"expectedMemberRevision": 3}, 400)
		f.api("POST", "maintenance-windows/preview", object{"scopeType": "GROUP", "scopeId": id}, 400)
		f.api("POST", "commands/preview", object{"groupIds": []string{id}}, 400)
	})
}
