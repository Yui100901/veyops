package control

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// Revoke the session between the route's initial role check and the command
// transaction, without depending on the timing of a concurrent HTTP client.
type graphCommandBody struct {
	*strings.Reader
	revoke func()
}

func (b *graphCommandBody) Read(p []byte) (int, error) {
	if b.revoke != nil {
		b.revoke()
		b.revoke = nil
	}
	return b.Reader.Read(p)
}

func TestGraphRunCommandRevocation(t *testing.T) {
	controlDatabases(t, testGraphRunCommandRevocation)
}

func testGraphRunCommandRevocation(t *testing.T, driver, location string) {
	db, err := store.Open(t.Context(), driver, location, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	api := New(db, false)
	router := chi.NewRouter()
	api.Register(router, map[string]bool{"execution-graphs": true}, "fixture")
	q := &request{api: api, Request: httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)}
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	project := uuid.NewString()
	put("insert into users(id,username,password_hash,role,created_at,updated_at) values('u','user','x','ADMIN',0,0)")
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'p','p','u',0,0)", project)
	put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g',?,1,'{}',0,0)", project)
	def := `{"flows":[{"id":"f","name":"review","nodes":[{"id":"start","type":"START"},{"id":"gate","type":"APPROVAL"},{"id":"end","type":"END"}],
		"edges":[{"from":"start","to":"gate"},{"from":"gate","to":"end"}]}]}`
	put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values('v','g',1,1,?,0,'u')", def)
	for _, tc := range []struct{ path, body, role, final string }{
		{"cancel", "{}", "OPERATOR", "CANCELLED"},
		{"nodes/gate/decision", `{"decision":"APPROVE"}`, "ADMIN", "SUCCESS"},
	} {
		run := uuid.NewString()
		put("update users set role=? where id='u'", tc.role)
		put(`insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at)
			values(?,?,'g',1,'f','review','u',?,'h','h','{"inputs":{}}','QUEUED',0)`, run, project, run)
		put(`insert into execution_node_runs(id,run_id,node_id,node_type,name,position,status,log) values
			(?,?,'start','START','start',0,'PENDING',''),(?,?,'gate','APPROVAL','gate',1,'PENDING',''),(?,?,'end','END','end',2,'PENDING','')`,
			run+"-start", run, run+"-gate", run, run+"-end", run)
		if err := api.graphRunner().Advance(t.Context(), run); err != nil {
			t.Fatal(err)
		}
		post := func(revoke bool, want int, status string, audits int) {
			t.Helper()
			token := tokenHash(uuid.NewString())
			put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values(?,'u',?,?,0)", uuid.NewString(), tokenHash(token), now()+600000)
			body := &graphCommandBody{Reader: strings.NewReader(tc.body)}
			if revoke {
				body.revoke = func() { put("update auth_sessions set revoked_at=? where token_hash=?", now(), tokenHash(token)) }
			}
			req := httptest.NewRequestWithContext(t.Context(), "POST", prefix+"projects/"+project+"/execution-graph/runs/"+run+"/"+tc.path, body)
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != want || body.revoke != nil {
				t.Fatalf("%s: HTTP %d, want %d after body read: %s", tc.path, w.Code, want, w.Body.String())
			}
			var flow, node string
			var count int
			err := q.row(`select r.status,n.status,(select count(*) from audit_logs where resource_id=r.id and actor_type='USER')
				from execution_flow_runs r join execution_node_runs n on n.run_id=r.id where r.id=? and n.node_id='gate'`, run).Scan(&flow, &node, &count)
			if err != nil || flow != status || node != status || count != audits {
				t.Errorf("%s after HTTP %d: run=%s approval=%s user audits=%d err=%v", tc.path, w.Code, flow, node, count, err)
			}
		}
		post(true, http.StatusUnauthorized, "WAITING", 0)
		post(false, http.StatusCreated, tc.final, 1)
	}
}
