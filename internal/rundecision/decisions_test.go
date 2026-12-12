package rundecision

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/store"
)

type fixture struct {
	*testing.T
	db *store.Store
}

func openFixture(t *testing.T) fixture {
	t.Helper()
	db, err := store.Open(t.Context(), "sqlite", filepath.Join(t.TempDir(), "state.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err = db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	f := fixture{t, db}
	for _, user := range []struct{ id, role string }{{"op", "OPERATOR"}, {"viewer", "VIEWER"}, {"other", "OPERATOR"}} {
		f.exec("insert into users(id,username,password_hash,role,created_at,updated_at) values(?,?,'x',?,0,0)", user.id, user.id, user.role)
	}
	return f
}
func (f fixture) exec(q string, args ...any) {
	f.Helper()
	if _, err := f.db.ExecContext(f.Context(), q, args...); err != nil {
		f.Fatal(err)
	}
}
func (f fixture) check(q, want string, args ...any) {
	f.Helper()
	var got string
	if err := f.db.QueryRowContext(f.Context(), q, args...).Scan(&got); err != nil || got != want {
		f.Fatalf("%s: got %q want %q, error %v", q, got, want, err)
	}
}
func (f fixture) apply(r Request, code int) Result {
	f.Helper()
	v, e := Apply(f.Context(), f.db, r)
	if e != nil || v.Code != code {
		f.Fatalf("%s: %+v %v, want %d", r.Operation, v, e, code)
	}
	return v
}
func TestCancelTreeRetryAndIsolation(t *testing.T) {
	f := openFixture(t)
	for _, p := range []string{"p", "elsewhere"} {
		f.exec("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,?,?,'op',0,0)", p, p, p)
		f.exec("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,'{}',0,0)", p, p)
		f.exec("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,1,1,'{}',0,'op')", p, p)
	}
	run := func(id, p, status string, parent any) {
		f.exec("insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,parent_run_id) values(?,?,?,1,'f','f','op',?,'h','h','{}',?,0,?)", id, p, p, id, status, parent)
	}
	run("root", "p", "RUNNING", nil)
	run("child", "p", "WAITING", "root")
	run("leaf", "p", "QUEUED", "child")
	run("done", "p", "SUCCESS", "root")
	run("foreign", "elsewhere", "RUNNING", "root")
	run("gone", "p", "RUNNING", "root")
	f.exec("update execution_flow_runs set deleted_at=1 where id='gone'")
	req := Request{Operation: "cancel-flow", Actor: "viewer", Project: "p", ID: "root"}
	f.apply(req, 403)
	req.Actor = "op"
	req.Project = "elsewhere"
	f.apply(req, 404)
	req.Project = "p"
	lost := errors.New("lease transferred")
	if _, err := ApplyGuarded(t.Context(), f.db, req, func(context.Context, *sql.Tx) error { return lost }); !errors.Is(err, lost) {
		t.Fatalf("expected a lease failure, got %v", err)
	}
	f.check("select status from execution_flow_runs where id='root'", "RUNNING")
	f.check("select status from execution_flow_runs where id='child'", "WAITING")
	f.check("select count(*) from audit_logs where action='execution-flow.cancel'", "0")
	for i := 0; i < 2; i++ {
		got := f.apply(req, 200)
		if !slices.Equal(got.Runs, []string{"leaf", "child", "root"}) {
			t.Fatal(got)
		}
	}
	for _, id := range []string{"leaf", "child", "root"} {
		f.check("select status from execution_flow_runs where id=?", "CANCEL_REQUESTED", id)
	}
	f.check("select status from execution_flow_runs where id='foreign'", "RUNNING")
	f.check("select status from execution_flow_runs where id='gone'", "RUNNING")
	f.check("select status from execution_flow_runs where id='done'", "SUCCESS")
	f.exec("update execution_flow_runs set status='CANCELLED' where status='CANCEL_REQUESTED'")
	if g := f.apply(req, 200); len(g.Runs) != 0 {
		t.Fatal(g)
	}
	req.ID = "done"
	f.apply(req, 409)
	f.check("select count(*) from audit_logs where action='execution-flow.cancel' and resource_id='root' and user_id='op'", "1")
}
func TestRejectOwnedProposalRetryExpiryAndAtomicAudit(t *testing.T) {
	f := openFixture(t)
	add := func(id, status string, expires int64) {
		f.exec("insert into ai_action_proposals(id,created_by,action_type,payload_json,preview_json,risk_level,status,expires_at,created_at) values(?,'viewer','command','{}','{}','HIGH',?,?,0)", id, status, expires)
	}
	future := time.Now().Add(time.Hour).UnixMilli()
	add("ok", "PENDING", future)
	add("expired", "PENDING", 0)
	add("active", "APPROVED", future)
	add("atomic", "PENDING", future)
	req := Request{Operation: "reject-proposal", ID: "ok", Actor: "other"}
	f.apply(req, 404)
	f.check("select status from ai_action_proposals where id='ok'", "PENDING")
	req.Actor = "viewer"
	for i := 0; i < 2; i++ {
		f.apply(req, 200)
	}
	f.check("select confirmed_by from ai_action_proposals where id='ok' and status='REJECTED'", "viewer")
	f.check("select count(*) from audit_logs where action='ai.proposal.reject' and resource_id='ok'", "1")
	req.ID = "expired"
	f.apply(req, 409)
	f.check("select status from ai_action_proposals where id='expired'", "EXPIRED")
	req.ID = "active"
	f.apply(req, 409)
	f.check("select status from ai_action_proposals where id='active'", "APPROVED")
	req.ID = "atomic"
	f.exec("create trigger fail_audit before insert on audit_logs begin select raise(abort,'simulated audit failure'); end")
	if _, e := Apply(t.Context(), f.db, req); e == nil {
		t.Fatal("expected failed audit")
	}
	f.check("select status from ai_action_proposals where id='atomic'", "PENDING")
	f.exec("update users set status='DISABLED' where id='viewer'")
	f.apply(req, 403)
}
