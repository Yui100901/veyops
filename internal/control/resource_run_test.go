package control

import (
	"maps"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// Use a real published flow whose LOG node completes without external SSH.
func newScopedRunFixture(t *testing.T, driver, location string) (*ruleFixture, releaseEnvironment, resourceScope) {
	t.Helper()
	f := newRuleFixture(t, driver, location)
	r := chi.NewRouter()
	f.q.api.Register(r, map[string]bool{"auth": true, "execution-graphs": true}, "fixture")
	f.router, f.base = r, "access/"
	env := releaseEnvironment{ID: uuid.NewString(), Name: "test", Revision: uuid.NewString(), ProjectID: f.project,
		FlowIDs: []string{"start"}, ServerIDs: []string{f.server}}
	scope := resourceScope{Restricted: true, Revision: uuid.NewString(), ProjectIDs: []string{f.project}, ServerIDs: []string{f.server},
		EnvironmentIDs: []string{env.ID}, RunEnvironmentIDs: []string{env.ID}}
	f.put(t, "update users set role='OPERATOR' where id='u'")
	f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0),(?,?,0)",
		resourceUserPrefix+"u", encode(scope), resourceEnvironmentPrefix+env.ID, encode(env))
	return f, env, scope
}

func TestScopedRun(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f, env, scope := newScopedRunFixture(t, driver, location)
		b := object{"environmentId": env.ID, "serverId": f.server, "flowId": "start", "version": 1}
		preview := f.post(t, "preview", b, 200)
		if len(items(preview["steps"])) != 3 || preview["projectId"] != f.project || preview["environmentId"] != env.ID ||
			strings.Contains(encode(preview), "ssh-token") || strings.Contains(encode(preview), "127.0.0.1") {
			t.Fatalf("invalid or overbroad preview %v", preview)
		}
		for k, v := range (object{"serverId": uuid.NewString(), "flowId": "second", "environmentId": uuid.NewString()}) {
			wrong := maps.Clone(b)
			wrong[k] = v
			f.post(t, "preview", wrong, 403)
		}
		wrong := maps.Clone(b)
		wrong["inputs"] = object{"serverIds": []string{f.server, uuid.NewString()}}
		f.post(t, "preview", wrong, 400)
		f.put(t, "update users set role='VIEWER'")
		f.post(t, "preview", b, 403)
		f.put(t, "update users set role='OPERATOR'")
		ruleResponse(t, f.call(t, "POST", "projects/"+f.project+"/execution-graph/flows/start/run-defaults",
			object{"idempotencyKey": uuid.NewString(), "version": 1}, nil), 403)
		run := maps.Clone(b)
		run["expectedConfigurationHash"], run["idempotencyKey"] = preview["configurationHash"], uuid.NewString()
		f.put(t, "update execution_graphs set published_version=null")
		f.post(t, "run", run, 409)
		f.put(t, "update execution_graphs set published_version=1")
		f.put(t, "update servers set is_active=0")
		f.post(t, "run", run, 400)
		f.put(t, "update servers set is_active=1")
		f.put(t, "update projects set deleted_at=1")
		f.post(t, "run", run, 404)
		f.put(t, "update projects set deleted_at=null")
		f.put(t, "update credentials set nonce='rotated'")
		f.post(t, "run", run, 409)
		f.put(t, "update credentials set nonce='ssh-token'")
		changed := maps.Clone(run)
		changed["inputs"] = object{"value": "changed"}
		f.post(t, "run", changed, 409)

		// Changing an environment, even if its server is still listed,
		// invalidates the old receipt. Revoked grants cannot reuse it either.
		env.Revision = uuid.NewString()
		f.put(t, "update system_settings set value_json=? where key=?", encode(env), resourceEnvironmentPrefix+env.ID)
		f.post(t, "run", run, 409)
		write := func(s resourceScope) {
			f.put(t, "update system_settings set value_json=? where key=?", encode(s), resourceUserPrefix+"u")
		}
		for i := range 4 {
			reduced := scope
			switch i {
			case 0:
				reduced.ProjectIDs = nil
			case 1:
				reduced.EnvironmentIDs = nil
			case 2:
				reduced.RunEnvironmentIDs = nil
			case 3:
				reduced.ServerIDs = nil
			}
			write(reduced)
			f.post(t, "run", run, 403)
		}
		write(scope)
		run["expectedConfigurationHash"] = f.post(t, "preview", b, 200)["configurationHash"]
		scope.Revision = uuid.NewString()
		write(scope)
		f.post(t, "run", run, 409)
		f.count(t, "execution_flow_runs", 0)

		run["expectedConfigurationHash"] = f.post(t, "preview", b, 200)["configurationHash"]
		other := make(chan *httptest.ResponseRecorder, 1)
		go func() { other <- f.call(t, "POST", "access/run", run, nil) }()
		first, second := f.call(t, "POST", "access/run", run, nil), <-other
		a := ruleResponse(t, first, 201)
		if duplicate := ruleResponse(t, second, 201); a["runId"] != duplicate["runId"] || a["status"] != "SUCCESS" {
			t.Fatalf("unexpected duplicate outcomes %v %v", a, duplicate)
		}
		f.count(t, "execution_flow_runs", 1)
		f.count(t, "audit_logs where action='execution-flow.run'", 1)
		view := ruleResponse(t, f.call(t, "GET", "access/workspace", nil, nil), 200)
		if len(items(view["runs"])) != 1 || at(items(view["runs"])[0], "id") != a["runId"] {
			t.Fatalf("missing run in scoped history %v", view["runs"])
		}
		scope.RunEnvironmentIDs = nil
		write(scope)
		f.post(t, "run", run, 403)
		write(resourceScope{Restricted: true, Revision: "disabled"})
		view = ruleResponse(t, f.call(t, "GET", "access/workspace", nil, nil), 200)
		if len(items(view["runs"])) != 0 {
			t.Fatal("revoked environment still shows run history")
		}
	})
}

func TestScopedArtifactAccess(t *testing.T) {
	env := releaseEnvironment{ServerIDs: []string{"allowed", "private"}}
	scope := resourceScope{Restricted: true, ServerIDs: []string{"allowed", "outside"}}
	for _, ev := range []artifactEvidence{
		{Row: object{"server_id": "private"}},
		{Physical: object{"serverId": "outside"}},
		{Host: sshTarget{ID: "private"}},
	} {
		pins := &needGraphArtifacts{selection: artifactSelection{Checks: []artifactEvidence{ev}}}
		if scopedArtifactAccess(pins, env, scope) == nil {
			t.Fatal("unauthorized artifact source accepted")
		}
	}
}
