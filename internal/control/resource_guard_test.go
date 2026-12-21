package control

import (
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestScopedAccountGuards(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f, _, scope := newScopedRunFixture(t, driver, location)
		router := chi.NewRouter()
		modules, e := Modules(strings.Join(availableModules, ","))
		if e != nil {
			t.Fatal(e)
		}
		f.q.api.Register(router, modules, "fixture")
		f.router = router
		call := func(method, path string, b object, status int) object {
			t.Helper()
			return ruleResponse(t, f.call(t, method, path, b, nil), status)
		}
		if call("GET", "auth/me", nil, 200)["restricted"] != true {
			t.Fatal("missing account boundary")
		}
		for _, path := range []string{"projects", "projects/" + f.project, "servers", "audit", "dashboard", "users", "access/catalog", "tasks/" + uuid.NewString() + "/logs/stream", "service-monitors/" + uuid.NewString() + "/logs/stream"} {
			call("GET", path, nil, 403)
		}
		for _, path := range []string{"ai/chat", "projects/" + f.project + "/execution-graph/flows/start/run-defaults", "projects/" + f.project + "/execution-graph/publish", "projects/" + f.project + "/execution-graph/flows/start/run-targets"} {
			call("POST", path, object{}, 403)
		}
		cmd := object{"name": "check", "confirmed": true, "command": "true", "serverIds": []string{f.server}}
		call("POST", "commands/execute", cmd, 403)
		scope.CommandServerIDs = []string{f.server}
		f.put(t, "update system_settings set value_json=? where key=?", encode(scope), resourceUserPrefix+"u")
		cmd["serverIds"] = []string{f.server, uuid.NewString()}
		call("POST", "commands/execute", cmd, 403)
		cmd["serverIds"] = []string{f.server}
		for _, key := range []string{"groupIds", "projectIds", "environmentIds", "tags", "sourceTaskId", "savedTargetId", "deploymentTargetIds"} {
			cmd[key] = []string{uuid.NewString()}
			if key == "sourceTaskId" || key == "savedTargetId" {
				cmd[key] = uuid.NewString()
			}
			call("POST", "commands/execute", cmd, 403)
			delete(cmd, key)
		}
		f.count(t, "tasks", 0)
		result := call("POST", "commands/execute", cmd, 201)
		if len(result) != 2 || result["id"] == nil || result["status"] == nil {
			t.Fatal("unexpected scoped command receipt", result)
		}
		f.count(t, "task_targets where server_id=?", 1, f.server)
		if _, err := f.q.prepareScheduled(object{"owner_id": "u"}, nil, nil); err == nil {
			t.Fatal("old schedule still executable")
		}
		// A malformed scope must not be interpreted as unrestricted.
		f.put(t, "update system_settings set value_json='{}' where key=?", resourceUserPrefix+"u")
		call("GET", "audit", nil, 403)
		call("POST", "commands/execute", cmd, 403)
		call("POST", "auth/logout", nil, 201)
		call("GET", "auth/me", nil, 401)
	})
}

func TestCreateRestrictedUser(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		router := chi.NewRouter()
		f.q.api.Register(router, map[string]bool{"auth": true}, "fixture")
		f.router = router
		account := object{"username": "limited", "role": "ADMIN", "password": "isolated-test-user", "restricted": true}
		ruleResponse(t, f.call(t, "POST", "users", account, nil), 400)
		account["role"] = "OPERATOR"
		user := ruleResponse(t, f.call(t, "POST", "users", account, nil), 201)
		id := field(user, "id")
		if user["restricted"] != true || id == "" {
			t.Fatal("invalid new user")
		}
		auth := object{"username": "limited", "password": account["password"]}
		me := ruleResponse(t, f.call(t, "POST", "auth/login", auth, map[string]string{}), 201)
		if me["restricted"] != true || me["mustChangePassword"] != true {
			t.Fatal("unexpected login state")
		}
		s, e := f.q.resourceScopeFor(id)
		if e != nil || !s.Restricted || s.Revision == "" || len(s.ProjectIDs)+len(s.EnvironmentIDs)+len(s.ServerIDs) != 0 {
			t.Fatal(s, e)
		}
		ruleResponse(t, f.call(t, "PATCH", "users/"+id, object{"role": "ADMIN"}, nil), 409)
		s.CommandServerIDs = []string{f.server}
		s.ServerIDs = []string{f.server}
		f.put(t, "update system_settings set value_json=? where key=?", encode(s), resourceUserPrefix+id)
		ruleResponse(t, f.call(t, "PATCH", "users/"+id, object{"role": "VIEWER"}, nil), 200)
		s2, e := f.q.resourceScopeFor(id)
		if e != nil || len(s2.CommandServerIDs) > 0 || !s2.Restricted || s2.Revision == s.Revision {
			t.Fatal("demotion retained execution grants", s2, e)
		}
		f.count(t, "auth_sessions where user_id=? and revoked_at is null", 0, id)
	})
}
