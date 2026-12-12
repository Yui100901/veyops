package graphadvance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/rundecision"
	"github.com/Yui100901/veyops/internal/store"
)

type fixture struct {
	*testing.T
	db  *store.Store
	r   *Runner
	now int64
}

func (f *fixture) exec(query string, args ...any) {
	f.Helper()
	if _, err := f.db.ExecContext(f.Context(), query, args...); err != nil {
		f.Fatal(err)
	}
}
func (f *fixture) check(query, want string, args ...any) {
	f.Helper()
	var got string
	if err := f.db.QueryRowContext(f.Context(), query, args...).Scan(&got); err != nil || want != got {
		f.Fatalf("%s: got %q want %q err=%v", query, got, want, err)
	}
}

func newFixture(t *testing.T, driver string) *fixture {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "run.db")
	if driver == "postgres" {
		dsn := os.Getenv("VEYOPS_TEST_POSTGRES_URL")
		if dsn == "" {
			t.Skip("set VEYOPS_TEST_POSTGRES_URL to exercise PostgreSQL")
		}
		admin, err := store.Open(ctx, driver, dsn, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { admin.Close() })
		schema := fmt.Sprintf("graphadvance_%d", time.Now().UnixNano())
		if _, err = admin.ExecContext(ctx, "create schema "+schema); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { admin.Exec("drop schema " + schema + " cascade") })
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("options", "-c search_path="+schema)
		u.RawQuery = q.Encode()
		path = u.String()
	}
	db, err := store.Open(ctx, driver, path, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err = db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	f := &fixture{T: t, db: db, r: New(db), now: 50000}
	f.r.now = func() int64 { return f.now }
	f.exec("insert into users(id,username,password_hash,role,created_at,updated_at) values('u','root','x','ADMIN',0,0),('op','op','x','OPERATOR',0,0)")
	f.exec("insert into projects(id,name,slug,created_by,created_at,updated_at) values('p','project','project','u',0,0)")
	f.exec("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g','p',1,'{}',0,0)")
	f.exec("insert into servers(id,name,host,username,created_at,updated_at) values('s','target','fixture.invalid','test',0,0)")
	f.exec(`insert into system_settings(key,value_json,updated_at) values('system:execution-defaults','{"maxConcurrentFlowsPerServer":1}',0)`)
	return f
}

var examples = `{"flows":[
 {"id":"route","model":"FLOW_V2","nodes":[
   {"id":"start","type":"START"},{"id":"choose","type":"CONDITION","condition":{"value":"release"}},
   {"id":"delay","type":"DELAY","delaySeconds":1},{"id":"skip","type":"LOG","message":"secret=private"},
   {"id":"parallel","type":"DELAY","delaySeconds":3},{"id":"join","type":"JOIN"},{"id":"end","type":"END"}],
  "edges":[{"from":"start","to":"choose"},{"from":"start","to":"parallel"},
   {"from":"choose","to":"delay","when":"TRUE"},{"from":"choose","to":"skip","when":"FALSE"},
   {"from":"skip","to":"join"},{"from":"delay","to":"join"},{"from":"parallel","to":"join"},{"from":"join","to":"end"}]},
 {"id":"approval","nodes":[{"id":"start","type":"START"},{"id":"gate","type":"APPROVAL","approval":{"timeoutSeconds":5}},{"id":"end","type":"END"}],
  "edges":[{"from":"start","to":"gate"},{"from":"gate","to":"end"}]},
 {"id":"parent","nodes":[{"id":"start","type":"START"},{"id":"call","type":"FLOW_CALL","flowId":"approval"},{"id":"end","type":"END"}],
  "edges":[{"from":"start","to":"call"},{"from":"call","to":"end"}]},
 {"id":"unsafe","nodes":[{"id":"start","type":"START"},{"id":"remote","type":"SHELL"},{"id":"end","type":"END"}],
  "edges":[{"from":"start","to":"remote"},{"from":"remote","to":"end"}]}
]}`

func (f *fixture) run(id, flow string, at int64, host, parent any) {
	f.Helper()
	snapshot := `{"inputs":{}}`
	if flow == "route" {
		snapshot = `{"inputs":{"value":"release"},"simplified":{"sources":[],"finish":{"workspaceRetention":"KEEP_ON_FAILURE"}},"deliveries":{},"children":{}}`
	}
	f.exec(`insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,
 idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,execution_server_id,parent_run_id)
 values($1,'p','g',1,$2,'name','u',$3,'request','config',$4,'QUEUED',$5,$6,$7)`, id, flow, id, snapshot, at, host, parent)
	var def struct{ Flows []object }
	if err := json.Unmarshal([]byte(examples), &def); err != nil {
		f.Fatal(err)
	}
	for _, v := range def.Flows {
		if v["id"] != flow {
			continue
		}
		for pos, n := range list(v["nodes"]) {
			node := obj(n)
			f.exec(`insert into execution_node_runs(id,run_id,node_id,node_type,name,position,status,log)
    values($1,$2,$3,$4,'node',$5,'PENDING','')`, id+"-"+text(node["id"]), id, node["id"], node["type"], pos)
		}
		return
	}
	f.Fatal("bad test flow")
}

func (f *fixture) start(id string) {
	f.Helper()
	if err := f.r.Advance(f.Context(), id); err != nil {
		f.Fatal(err)
	}
}
func (f *fixture) status(id, expected string) {
	f.Helper()
	f.check("select status from execution_flow_runs where id=$1", expected, id)
}
func (f *fixture) node(id, expected string) {
	f.Helper()
	f.check("select status from execution_node_runs where id=$1", expected, id)
}
func (f *fixture) decide(id, actor, decision, hash string, want int) {
	f.Helper()
	code, msg, err := f.r.Decide(f.Context(), actor, "p", id, "gate", decision, hash)
	if err != nil || code != want {
		f.Fatalf("decision on %s: %d %q %v", id, code, msg, err)
	}
}
func (f *fixture) tick() {
	f.Helper()
	if err := f.r.Tick(f.Context()); err != nil {
		f.Fatal(err)
	}
}

func TestStandaloneAdvancement(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			f := newFixture(t, driver)
			f.exec(`insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_by,created_at)
    values('v','g',1,1,$1,'u',0)`, examples)
			f.fifoAndRestart()
			f.decisions()
			f.linkedRuns()
			f.safety()
		})
	}
}

func (f *fixture) fifoAndRestart() {
	f.run("first", "route", 1, "s", nil)
	f.run("second", "approval", 2, "s", nil)
	f.start("second")
	f.status("second", "QUEUED")
	f.start("first")
	f.status("first", "WAITING")
	f.node("first-delay", "WAITING")
	f.node("first-skip", "SKIPPED")
	f.node("first-parallel", "WAITING")
	f.check("select execution_admitted_at from execution_flow_runs where id='first'", "50000")
	f.start("second")
	f.status("second", "QUEUED")
	f.exec("update execution_graph_versions set retired_at=1")
	f.exec("update execution_graphs set draft_json='{}',revision=2")
	// The active run uses its own version, not the current draft or latest publication.
	f.r = New(f.db)
	f.r.now = func() int64 { return f.now }
	f.now += 1000
	f.tick()
	f.node("first-delay", "SUCCESS")
	f.node("first-join", "PENDING")
	f.node("first-parallel", "WAITING")
	f.status("second", "QUEUED")
	f.now += 2000
	f.tick()
	f.status("first", "SUCCESS")
	f.node("first-join", "SUCCESS")
	f.check("select output_json from execution_node_runs where id='first-end'", `{"artifactIds":[],"sources":[]}`)
	f.status("second", "WAITING")
	f.check("select started_at from execution_node_runs where id='second-gate'", "53000")
	f.now += 2000
	f.tick()
	f.check("select started_at from execution_node_runs where id='second-gate'", "53000")
	f.exec("update execution_graph_versions set retired_at=null")
}

func (f *fixture) decisions() {
	ctx := f.Context()
	f.decide("second", "op", "APPROVE", "", 403)
	f.decide("second", "u", "APPROVE", "wrong", 409)
	f.node("second-gate", "WAITING")
	if code, _, err := f.r.Decide(ctx, "u", "another", "second", "gate", "REJECT", ""); code != 404 || err != nil {
		f.Fatal(code, err)
	}
	results := make(chan int, 2)
	for _, decision := range []string{"APPROVE", "REJECT"} {
		go func() {
			code, _, err := f.r.Decide(ctx, "u", "p", "second", "gate", decision, "")
			if err != nil {
				f.Errorf("competing decisions: %v", err)
			}
			results <- code
		}()
	}
	codes := []int{<-results, <-results}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{200, 409}) {
		f.Fatal(codes)
	}
	f.check("select count(*) from audit_logs where resource_id='second' and action='execution-flow.approval.decision'", "1")
	f.run("reject", "approval", 3, nil, nil)
	f.start("reject")
	f.decide("reject", "u", "REJECT", "", 200)
	f.status("reject", "FAILED")
	f.node("reject-end", "SKIPPED")
	f.run("expiry", "approval", 4, nil, nil)
	f.start("expiry")
	f.now += 5000
	f.decide("expiry", "u", "APPROVE", "", 409)
	f.tick()
	f.status("expiry", "TIMED_OUT")
	f.node("expiry-gate", "TIMED_OUT")
	f.check("select count(*) from audit_logs where resource_id='expiry' and action='execution-flow.approval.expired' and actor_type='SYSTEM'", "1")
	f.run("timer", "approval", 5, nil, nil)
	f.start("timer")
	f.now += 5000
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := f.r.Advance(ctx, "timer"); err != nil {
				f.Error(err)
			}
		})
	}
	wg.Wait()
	f.check("select count(*) from audit_logs where resource_id='timer' and action='execution-flow.approval.expired'", "1")
}

func (f *fixture) cancel(id string) (rundecision.Result, error) {
	req := rundecision.Request{Operation: "cancel-flow", Actor: "op", Project: "p", ID: id}
	check := func(ctx context.Context, tx *sql.Tx) error {
		code, msg, err := f.r.CheckCancelTx(ctx, tx, "p", id)
		if err != nil {
			return err
		}
		if code == 409 {
			return ErrUnsupported
		}
		if code != 200 {
			return errors.New(msg)
		}
		return nil
	}
	return rundecision.ApplyGuarded(f.Context(), f.db, req, check)
}

func (f *fixture) linkedRuns() {
	ctx := f.Context()
	for _, id := range []string{"parent", "cancel"} {
		f.run(id, "parent", 6, nil, nil)
		f.run(id+"-child", "approval", 7, nil, id)
		f.exec("update execution_node_runs set status='SUCCESS' where id=$1", id+"-start")
		f.exec("update execution_node_runs set status='WAITING',child_run_id=$1 where id=$2", id+"-child", id+"-call")
		f.start(id + "-child")
		f.start(id)
		f.status(id, "WAITING")
	}
	f.decide("parent-child", "u", "APPROVE", "", 200)
	f.status("parent", "SUCCESS")
	f.node("parent-call", "SUCCESS")
	f.check("select output_json from execution_node_runs where id='parent-call'", `{"childRunId":"parent-child"}`)
	// A single dispatch below the root must veto the whole transaction.
	f.exec("update execution_node_runs set dispatch_json='{}' where id='cancel-child-gate'")
	if _, err := f.cancel("cancel"); !errors.Is(err, ErrUnsupported) {
		f.Fatal("cancelled a parent with an unsupported child", err)
	}
	f.status("cancel", "WAITING")
	f.status("cancel-child", "WAITING")
	f.exec("update execution_node_runs set dispatch_json=null where id='cancel-child-gate'")
	result, err := f.cancel("cancel")
	if err != nil || result.Code != 200 {
		f.Fatal(result, err)
	}
	f.decide("cancel-child", "u", "APPROVE", "", 409)
	// Simulate process death after cancellation was committed.
	f.tick()
	f.status("cancel", "CANCELLED")
	f.status("cancel-child", "CANCELLED")
	f.node("cancel-child-gate", "CANCELLED")
	f.node("cancel-end", "SKIPPED")
	f.check("select count(*) from audit_logs where action='execution-flow.cancel'", "1")

	// Even a same-version link must point to the published callee. Neither
	// side can advance, and a terminal mismatched child still vetoes cancel.
	f.run("mixed", "parent", 6, nil, nil)
	f.run("mixed-child", "route", 7, nil, "mixed")
	f.exec("update execution_node_runs set status='WAITING',child_run_id='mixed-child' where id='mixed-call'")
	for _, id := range []string{"mixed", "mixed-child"} {
		if err := f.r.Advance(ctx, id); !errors.Is(err, ErrUnsupported) {
			f.Fatal("advanced mismatched child link", id, err)
		}
		f.status(id, "QUEUED")
	}
	for _, state := range []string{"QUEUED", "SUCCESS"} {
		f.exec("update execution_flow_runs set status=$1 where id='mixed-child'", state)
		if _, err := f.cancel("mixed"); !errors.Is(err, ErrUnsupported) {
			f.Fatal("cancelled mismatched child link", state, err)
		}
		f.status("mixed", "QUEUED")
	}
}

func (f *fixture) safety() {
	ctx := f.Context()
	f.run("wrong-host", "route", 8, nil, nil)
	f.exec(`update execution_flow_runs set inputs_json='{"inputs":{},"simplified":{"placement":{"location":"TARGET","target":{"id":"s"}}}}' where id='wrong-host'`)
	if !errors.Is(f.r.Advance(ctx, "wrong-host"), ErrUnsupported) {
		f.Fatal("bypassed the frozen server queue")
	}
	f.status("wrong-host", "QUEUED")
	f.node("wrong-host-start", "PENDING")
	f.run("blocked", "approval", 8, nil, nil)
	f.exec("update execution_node_runs set dispatch_json='{}' where id='blocked-gate'")
	if !errors.Is(f.r.Advance(ctx, "blocked"), ErrUnsupported) {
		f.Fatal("accepted a dispatch")
	}
	_, err := f.cancel("blocked")
	if !errors.Is(err, ErrUnsupported) {
		f.Fatal("cancelled a run with pending dispatch", err)
	}
	f.status("blocked", "QUEUED")
	f.node("blocked-start", "PENDING")
	f.run("guarded", "approval", 9, nil, nil)
	lost := errors.New("lost lease")
	f.r.Guard = func(context.Context, *sql.Tx) error { return lost }
	if !errors.Is(f.r.Advance(ctx, "guarded"), lost) {
		f.Fatal("accepted a stale worker")
	}
	f.status("guarded", "QUEUED")
	f.r.Guard = nil
	f.start("guarded")
	f.r.Guard = func(context.Context, *sql.Tx) error { return lost }
	if _, _, err := f.r.Decide(ctx, "u", "p", "guarded", "gate", "APPROVE", ""); !errors.Is(err, lost) {
		f.Fatal(err)
	}
	f.node("guarded-gate", "WAITING")
	f.r.Guard = nil
	for i := range 51 {
		f.run(fmt.Sprintf("unsafe-%02d", i), "unsafe", 10, nil, nil)
	}
	f.run("next", "route", 11, nil, nil)
	f.exec(`update execution_flow_runs set inputs_json='{"inputs":{"value":"other"}}' where id='next'`)
	f.tick()
	f.status("next", "QUEUED")
	f.tick()
	f.status("unsafe-00", "QUEUED")
	f.node("unsafe-00-start", "PENDING")
	f.node("next-skip", "SUCCESS")
	f.check("select log from execution_node_runs where id='next-skip'", "secret=[REDACTED]")
	f.status("next", "WAITING")
}
