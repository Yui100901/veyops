package control

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// Optional production Web + Go API check. The regular API suite exercises the
// same scope without Node, a compiled Web bundle or a local Chromium binary.
func TestFlowFeedbackBrowser(t *testing.T) {
	dist := os.Getenv("VEYOPS_TEST_WEB_DIST")
	if dist == "" {
		t.Skip("set VEYOPS_TEST_WEB_DIST to a built apps/web/dist directory")
	}
	if _, err := os.Stat(filepath.Join(dist, "index.html")); err != nil {
		t.Fatal(err)
	}
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f, env, scope := newScopedRunFixture(t, driver, location)
		r := chi.NewRouter()
		m, _ := Modules("*")
		a := f.q.api
		a.Register(r, m, "fixture")
		f.router = r
		reader, readerID := scopedMember(t, f, "handover", env, false)
		scopedMember(t, f, "unassigned", env, false)
		_, adminID := scopedMember(t, f, "manager", env, false)
		f.put(t, "delete from system_settings where key=?", resourceUserPrefix+adminID)
		f.put(t, "update users set role='ADMIN' where id=?", adminID)
		scope.HistoryEnvironmentIDs = scope.EnvironmentIDs
		scope.RunEnvironmentIDs = nil
		f.put(t, "update system_settings set value_json=? where key=?", encode(scope), resourceUserPrefix+readerID)
		password := randomHex(24)
		hash, err := a.hash(t.Context(), password)
		if err != nil {
			t.Fatal(err)
		}
		f.put(t, "update users set password_hash=?", hash)
		ruleResponse(t, reader.call(t, "PUT", "notifications/flows", object{"subscriptions": []object{{"projectId": f.project, "mode": "ALL"}}}, nil), 200)
		id := uuid.NewString()
		stamp := now() + 1
		input := object{"resourceEnvironmentId": env.ID, "runNumber": 52, "trigger": object{"ref": "refs/heads/release/scope", "commitSha": strings.Repeat("d", 40)}}
		f.put(t, `insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,finished_at,execution_server_id)
			values(?,?,?,1,'start','ScopePilot','u',?,'test','hash',?,'FAILED',?,?,?)`, id, f.project, f.project, id, encode(input), stamp-1, stamp, f.server)
		f.put(t, `insert into execution_node_runs(id,run_id,node_id,name,node_type,position,status,log,finished_at) values(?,?,'compile','SampleCompile','BUILD',1,'FAILED','PRIVATE_LOG',?)`, uuid.NewString(), id, stamp)
		if err := a.FlowNoticeSweep(func(context.Context, *sql.Tx) error { return nil })(t.Context(), stamp); err != nil {
			t.Fatal(err)
		}

		mux := http.NewServeMux()
		mux.Handle(prefix, r)
		mux.Handle("/", http.FileServer(http.Dir(dist)))
		server := httptest.NewServer(mux)
		defer server.Close()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "node", "../../tools/acceptance/flow-feedback-live.cjs")
		cmd.Stdin = strings.NewReader(encode(object{"base": server.URL, "password": password, "readerId": readerID, "runId": id}))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("live feedback: %v %s", err, strings.ReplaceAll(string(out), password, "[hidden]"))
		}
		t.Log(strings.TrimSpace(string(out)))
	})
}
