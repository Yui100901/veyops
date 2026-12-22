package control

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"

	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestFlowNoticeInbox(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f, env, scope := newScopedRunFixture(t, driver, location)
		router := chi.NewRouter()
		modules, _ := Modules("*")
		f.q.api.Register(router, modules, "fixture")
		f.router = router
		reader, readerID := scopedMember(t, f, "handover", env, false)
		other, _ := scopedMember(t, f, "other", env, false)
		admin, adminID := scopedMember(t, f, "manager", env, false)
		f.put(t, "delete from system_settings where key=?", resourceUserPrefix+adminID)
		f.put(t, "update users set role='ADMIN' where id=?", adminID)
		scope.HistoryEnvironmentIDs = scope.EnvironmentIDs
		scope.RunEnvironmentIDs = nil
		save := func() {
			f.put(t, "update system_settings set value_json=? where key=?", encode(scope), resourceUserPrefix+readerID)
		}
		save()
		call := func(member ruleFixture, verb, path string, b object, status int) object {
			t.Helper()
			w := member.call(t, verb, path, b, nil)
			if strings.Contains(w.Body.String(), "PRIVATE") || strings.Contains(w.Body.String(), "ssh-token") {
				t.Fatalf("leak: %s", w.Body)
			}
			return ruleResponse(t, w, status)
		}
		configure := func(member ruleFixture, list []any, status int) {
			t.Helper()
			call(member, "PUT", "notifications/flows", object{"subscriptions": list}, status)
		}
		project := object{"projectId": env.ProjectID, "mode": "ALL"}
		selected := object{"projectId": env.ProjectID, "flowId": "start", "mode": "RECOVERY"}
		for _, bad := range []object{{"projectId": uuid.NewString(), "mode": "ALL"}, {"projectId": env.ProjectID, "flowId": "second", "mode": "ALL"}, {"projectId": env.ProjectID, "flowId": 42, "mode": "ALL"}, {"projectId": env.ProjectID, "mode": "EMAIL"}} {
			configure(reader, []any{bad}, 400)
		}
		configure(reader, []any{project, project}, 400)
		configure(reader, []any{project, selected}, 200)
		configure(other, []any{project}, 200)
		configure(*f, []any{object{"projectId": env.ProjectID, "mode": "FAILURE"}}, 200)
		configure(admin, []any{project}, 200)
		call(reader, "GET", "notifications/preferences", nil, 403)
		call(reader, "GET", "notifications/subscriptions", nil, 403)
		prefs := call(reader, "GET", "notifications/flows", nil, 200)
		if len(items(prefs["subscriptions"])) != 2 || strings.Contains(encode(prefs), "second") {
			t.Fatal(prefs)
		}
		f.put(t, `insert into operations_notices(id,user_id,event_key,title,message,href,level,created_at) values(?,?,'old','PRIVATE','other','#','WARNING',1)`, uuid.NewString(), readerID)
		f.put(t, "update notification_preferences set email_enabled=1,email='notify@example.invalid',verified_at=1")
		tick := func() error {
			// A fresh API instance on every pass exercises persistent state.
			a := New(f.q.api.Database, false)
			return a.FlowNoticeSweep(func(context.Context, *sql.Tx) error { return nil })(t.Context(), now())
		}
		drain := func() {
			t.Helper()
			if err := tick(); err != nil {
				t.Fatal(err)
			}
		}
		inbox := func(member ruleFixture, want int) []any {
			t.Helper()
			body := call(member, "GET", "notifications?unread=true", nil, 200)
			unread := call(member, "GET", "notifications/unread-count", nil, 200)
			if int(unread["unreadCount"].(float64)) != want || body["unreadCount"] != unread["unreadCount"] || len(items(body["items"])) != want {
				t.Fatalf("want %d, got %v %v", want, unread, body)
			}
			return items(body["items"])
		}
		stamp := now()
		run := func(server, status, verification string) string {
			t.Helper()
			stamp++
			id := uuid.NewString()
			snap := object{"resourceEnvironmentId": env.ID, "trigger": object{"commitSha": strings.Repeat("a", 40)}, "script": "PRIVATE"}
			if verification != "" {
				snap["deploymentFence"] = object{"key": "deploy", "verification": "check"}
				f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,?)", runledger.ResultPrefix+id, encode(runledger.Result{Key: "deploy", Applied: true, Verification: verification}), stamp)
			}
			f.put(t, `insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,finished_at,execution_server_id)
				values(?,?,?,1,'start','Demo','u',?,'test','hash',?,?,?,?,?)`, id, f.project, f.project, id, encode(snap), status, stamp-1, stamp, server)
			f.put(t, `insert into execution_node_runs(id,run_id,node_id,name,node_type,position,status,log,finished_at) values(?,?,'compile','Compile','BUILD',1,?,'PRIVATE',?)`, uuid.NewString(), id, status, stamp)
			return id
		}
		run(f.server, "SUCCESS", "")
		drain()
		inbox(reader, 0)
		inbox(admin, 1)
		broken := run(f.server, "FAILED", "")
		f.put(t, "alter table operations_notices rename to missing_inbox")
		if err := tick(); err == nil {
			t.Fatal("notification failure ignored")
		}
		f.count(t, "execution_flow_runs where id=? and status='FAILED'", 1, broken)
		f.put(t, "alter table missing_inbox rename to operations_notices")
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				if err := tick(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		first := obj(inbox(reader, 1)[0])
		if first["stage"] != "FLOW" || !strings.Contains(field(first, "message"), "Compile") || !strings.Contains(field(first, "href"), broken) || first["mailStatus"] != nil {
			t.Fatal(first)
		}
		call(reader, "GET", "access/history/"+broken, nil, 200)
		if len(items(call(reader, "GET", "notifications?projectId="+uuid.NewString(), nil, 200)["items"])) != 0 {
			t.Fatal("cross project")
		}
		run(f.server, "FAILED", "")
		run(f.server, "CANCELLED", "")
		run(f.server, "SUCCESS", "")
		run(f.server, "SUCCESS", "")
		drain()
		if latest := obj(inbox(reader, 3)[0]); !strings.Contains(field(latest, "title"), "已恢复") {
			t.Fatal(latest)
		}
		inbox(*f, 2)
		inbox(admin, 6)
		inbox(other, 0)
		run(f.server, "FAILED", "FAILED")
		run(f.server, "SUCCESS", "UNCONFIGURED")
		drain()
		if v := obj(inbox(reader, 4)[0]); !strings.Contains(field(v, "title"), "业务检查失败") {
			t.Fatal(v)
		}
		run(f.server, "SUCCESS", "PASSED")
		drain()
		if v := obj(inbox(reader, 5)[0]); !strings.Contains(field(v, "title"), "已恢复") {
			t.Fatal(v)
		}
		batch, second := uuid.NewString(), uuid.NewString()
		one, two := run(f.server, "TIMED_OUT", ""), run(second, "RUNNING", "")
		f.put(t, "insert into release_batches(id,project_id,inputs_json,created_at) values(?,?,'{}',?)", batch, f.project, stamp)
		f.put(t, "insert into release_batch_members(run_id,batch_id,server_id,attempt) values(?,?,?,1),(?,?,?,1)", one, batch, f.server, two, batch, second)
		drain()
		inbox(reader, 5)
		f.put(t, "update execution_flow_runs set status='SUCCESS' where id=?", two)
		drain()
		if v := obj(inbox(admin, 10)[0]); len(items(v["runs"])) != 2 || !strings.Contains(field(v, "title"), "部分目标失败") {
			t.Fatal(v)
		}
		if v := obj(inbox(reader, 6)[0]); len(items(v["runs"])) != 1 || !strings.Contains(field(v, "title"), "运行超时") || strings.Contains(encode(v), two) {
			t.Fatal(v)
		}
		call(reader, "PATCH", "notifications/"+field(first, "id")+"/read", nil, 200)
		inbox(reader, 5)
		scope.HistoryEnvironmentIDs = nil
		save()
		inbox(reader, 0)
		call(reader, "GET", "access/history/"+broken, nil, 404)
		call(reader, "PATCH", "notifications/"+field(first, "id")+"/read", nil, 404)
		call(reader, "PATCH", "notifications/read-all", nil, 200)
		scope.HistoryEnvironmentIDs = scope.EnvironmentIDs
		save()
		inbox(reader, 5)
		call(reader, "PATCH", "notifications/read-all", nil, 200)
		inbox(reader, 0)
		// The same multi-branch rule may run on the same server for many
		// repositories and refs. Only a new success in the failed scope counts.
		build := func(repo, branch, revision, status string) {
			t.Helper()
			id := run(f.server, status, "")
			pushed := object{"repositoryId": repo, "ref": "refs/heads/" + branch, "commitSha": strings.Repeat(revision, 40)}
			snap := object{"resourceEnvironmentId": env.ID, "trigger": pushed, "simplified": object{"sources": []any{
				object{"source": object{"repositoryId": "shared", "ref": "refs/heads/main", "commitSha": strings.Repeat("c", 40)}},
				object{"source": pushed},
			}}}
			f.put(t, "update execution_flow_runs set inputs_json=? where id=?", encode(snap), id)
		}
		build("app", "release/one", "a", "FAILED")
		build("app", "release/two", "b", "SUCCESS")
		build("different", "release/one", "b", "SUCCESS")
		drain()
		if message := field(obj(inbox(reader, 1)[0]), "message"); !strings.Contains(message, "refs/heads/release/one") || !strings.Contains(message, strings.Repeat("a", 12)) || strings.Contains(message, strings.Repeat("c", 12)) {
			t.Fatalf("notice did not identify the triggering source: %s", message)
		}
		build("app", "release/one", "b", "SUCCESS")
		drain()
		if !strings.Contains(field(obj(inbox(reader, 2)[0]), "title"), "已恢复") {
			t.Fatal("matching branch did not recover")
		}
		call(reader, "PATCH", "notifications/read-all", nil, 200)
		f.count(t, "notification_mail", 0)
		f.count(t, "notification_events", 0)
		f.count(t, "operations_notices where event_key='old' and read_at is null", 1)
		configure(reader, []any{}, 200)
		run(f.server, "FAILED", "")
		drain()
		inbox(reader, 0)
	})
}
