package control

import (
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestTeamHistory(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f, env, _ := newScopedRunFixture(t, driver, location)
		modules, err := Modules(strings.Join(availableModules, ","))
		if err != nil {
			t.Fatal(err)
		}
		router := chi.NewRouter()
		f.q.api.Register(router, modules, "fixture")
		f.router = router
		reader, uid := scopedMember(t, f, "handover", env, false)
		reader.put(t, "update users set role='VIEWER' where id=?", uid)
		admin, adminID := scopedMember(t, f, "manager", env, false)
		f.put(t, "delete from system_settings where key=?", resourceUserPrefix+adminID)
		f.put(t, "update users set role='ADMIN' where id=?", adminID)
		get := func(member ruleFixture, path string, status int) object {
			t.Helper()
			v := ruleResponse(t, member.call(t, "GET", "access/history"+path, nil, nil), status)
			for _, secret := range []string{"PRIVATE", "payload", "/tmp/hidden", "ssh-token", "127.0.0.1", "log_file_key", "credentials", "taskId", "scriptText"} {
				if strings.Contains(encode(v), secret) {
					t.Fatalf("leaked %q in %v", secret, v)
				}
			}
			return v
		}
		if len(items(get(reader, "", 200)["items"])) != 0 {
			t.Fatal("empty project has runs")
		}
		start := func() string {
			t.Helper()
			body := object{"environmentId": env.ID, "serverId": f.server, "flowId": "start", "version": 1}
			p := f.post(t, "preview", body, 200)
			body["idempotencyKey"], body["expectedConfigurationHash"] = uuid.NewString(), p["configurationHash"]
			return field(f.post(t, "run", body, 201), "runId")
		}
		old, recent, other, removed, automatic := start(), start(), start(), start(), start()
		f.put(t, "update execution_flow_runs set created_at=42,finished_at=144 where id=?", old)
		f.put(t, "update execution_flow_runs set status='FAILED',created_at=43,finished_at=146 where id=?", recent)
		f.put(t, "update execution_node_runs set name='password=PRIVATE',log='command /tmp/hidden token=PRIVATE',status='FAILED' where run_id=? and node_id='log'", recent)
		f.put(t, "update execution_flow_runs set inputs_json=?,flow_name='PRIVATE' where id=?", encode(object{"resourceEnvironmentId": uuid.NewString()}), other)
		f.put(t, "update execution_flow_runs set deleted_at=1,flow_name='PRIVATE' where id=?", removed)
		// A 13-digit number cannot occur as a substring of a random UUID.
		f.put(t, "update execution_flow_runs set inputs_json=?,created_at=44 where id=?", encode(object{"runNumber": 7851000000001, "scriptText": "PRIVATE", "trigger": object{"ref": "refs/heads/alpha", "commitSha": strings.Repeat("a", 40)}}), automatic)
		if len(items(get(*f, "", 200)["items"])) != 2 {
			t.Fatal("creator saw untagged or deleted run")
		}
		get(*f, "/"+other, 404)
		get(reader, "/"+recent, 404)
		if len(items(get(reader, "?q=Build", 200)["items"])) != 0 {
			t.Fatal("visibility granted history access")
		}
		path := "users/" + uid + "/access"
		scope := ruleResponse(t, admin.call(t, "GET", path, nil, nil), 200)
		scope["historyEnvironmentIds"] = []string{uuid.NewString()}
		ruleResponse(t, admin.call(t, "PUT", path, scope, nil), 400)
		scope["historyEnvironmentIds"] = []string{env.ID}
		scope = ruleResponse(t, admin.call(t, "PUT", path, scope, nil), 200)
		login := func() {
			reader.token = randomHex(32)
			f.put(t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values(?,?,?,?,0)", uuid.NewString(), uid, tokenHash(reader.token), now()+600000)
		}
		login()
		f.put(t, "update execution_flow_runs set inputs_json=? where id=?", encode(object{"resourceEnvironmentId": env.ID, "simplified": object{"sources": []any{object{"source": object{"commitSha": strings.Repeat("b", 40), "ref": "refs/tags/stable"}}}}}), old)
		first := get(reader, "?projectId="+env.ProjectID+"&environmentId="+env.ID+"&serverId="+f.server+"&flowId=start&limit=1", 200)
		if len(items(first["items"])) != 1 || at(items(first["items"])[0], "id") != automatic || first["nextCursor"] == nil {
			t.Fatal(first)
		}
		rest := get(reader, "?cursor="+field(first, "nextCursor"), 200)
		if len(items(rest["items"])) != 2 || rest["nextCursor"] != nil {
			t.Fatal(rest)
		}
		for _, q := range []string{"?q=stable", "?q=alpha", "?q=7851000000001", "?q=" + strings.Repeat("a", 24), "?filter=FAILED", "?status=FAILED"} {
			if v := get(reader, q, 200); len(items(v["items"])) != 1 {
				t.Fatal(q, v)
			}
		}
		for _, q := range []string{"?q=%25", "?q=PRIVATE", "?filter=CURRENT", "?filter=VERIFIED", "?filter=PENDING", "?projectId=" + uuid.NewString(), "?flowId=second", "?environmentId=" + uuid.NewString(), "?serverId=" + uuid.NewString()} {
			if v := get(reader, q, 200); len(items(v["items"])) != 0 {
				t.Fatal("leaked results", q, v)
			}
		}
		for _, q := range []string{"?limit=0", "?limit=999", "?cursor=bad", "?filter=all"} {
			get(reader, q, 400)
		}
		detail := get(reader, "/"+recent, 200)
		if detail["durationMs"] != float64(103) || at(detail, "failure", "nodeId") != "log" || at(detail, "failure", "summary") == nil || len(items(detail["nodes"])) != 3 {
			t.Fatal("missing safe failure", detail)
		}
		get(reader, "/"+other, 404)
		get(reader, "/"+removed, 404)
		get(reader, "/"+recent+"?projectId="+uuid.NewString(), 404)
		ruleResponse(t, reader.call(t, "GET", "tasks/"+recent+"/logs/stream", nil, nil), 403)
		ruleResponse(t, reader.call(t, "POST", "access/preview", object{"environmentId": env.ID, "serverId": f.server, "flowId": "start", "version": 1}, nil), 403)
		scope["historyEnvironmentIds"] = []string{}
		ruleResponse(t, admin.call(t, "PUT", path, scope, nil), 200)
		login()
		get(reader, "/"+recent, 404)
		if len(items(get(reader, "", 200)["items"])) != 0 {
			t.Fatal("revoked history")
		}
	})
}
