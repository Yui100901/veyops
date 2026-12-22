package taskworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/Yui100901/veyops/internal/tasklog"
	"github.com/google/uuid"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func databases(t *testing.T, run func(*testing.T, *Queue, *Queue)) {
	t.Helper()
	databasesAt(t, func(t *testing.T, a, b *Queue, _ string) { run(t, a, b) })
}
func databasesAt(t *testing.T, run func(*testing.T, *Queue, *Queue, string)) {
	t.Helper()
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx := t.Context()
			loc := filepath.Join(t.TempDir(), "ledger.db")
			if driver == "postgres" {
				dsn := os.Getenv("VEYOPS_TEST_POSTGRES_URL")
				if dsn == "" {
					t.Skip("no PostgreSQL fixture")
				}
				admin, e := store.Open(ctx, driver, dsn, false)
				if e != nil {
					t.Fatal(e)
				}
				defer admin.Close()
				schema := "worker_" + strings.ReplaceAll(uuid.NewString(), "-", "")
				if _, e = admin.Exec("create schema " + schema); e != nil {
					t.Fatal(e)
				}
				defer admin.Exec("drop schema " + schema + " cascade")
				u, e := url.Parse(dsn)
				if e != nil {
					t.Fatal(e)
				}
				qs := u.Query()
				qs.Set("options", "-c search_path="+schema)
				u.RawQuery = qs.Encode()
				loc = u.String()
			}
			a, e := store.Open(ctx, driver, loc, false)
			if e != nil {
				t.Fatal(e)
			}
			defer a.Close()
			if e = a.Migrate(ctx); e != nil {
				t.Fatal(e)
			}
			b, e := store.Open(ctx, driver, loc, false)
			if e != nil {
				t.Fatal(e)
			}
			defer b.Close()
			qa, qb := NewQueue(a), NewQueue(b)
			statement(t, qa, "insert into users(id,username,password_hash,created_at,updated_at) values('operator','operator','x',0,0)")
			statement(t, qa, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values('cred','fixture','SSH_PASSWORD','x','rev','x','operator',0,0)")
			run(t, qa, qb, loc)
		})
	}
}
func statement(t *testing.T, q *Queue, s string, args ...any) {
	t.Helper()
	if _, e := q.db.Exec(q.sql(s), args...); e != nil {
		t.Fatal(e)
	}
}
func seedJob(t *testing.T, q *Queue, n int) (string, Plan) {
	t.Helper()
	id := uuid.NewString()
	p := Plan{Strategy: "PARALLEL", FailurePolicy: "CONTINUE", MaxParallel: 10, Timeout: 30, Steps: []Step{{Name: "verify", Command: "check"}}}
	for i := 0; i < n; i++ {
		s := Target{ID: uuid.NewString(), Host: "loopback", Name: fmt.Sprint(i), Port: 22, Username: "ops", CredentialID: "cred", CredentialNonce: "rev", HostKeyFingerprint: "fixture"}
		p.Targets = append(p.Targets, s)
		statement(t, q, `insert into servers(id,name,host,port,username,credential_id,host_key_fingerprint,created_at,updated_at) values($1,$2,'loopback',22,'ops','cred','fixture',0,0)`, s.ID, s.Name)
	}
	body, _ := json.Marshal(p)
	// Actual TS snapshots use lower camel case and are also replayed by the HTTP integration.
	statement(t, q, `insert into tasks(id,task_type,created_by,payload_json,log_file_key,created_at,updated_at) values($1,'COMMAND','operator',$2,$3,0,0)`, id, string(body), "logs/2026/12/"+id+".log")
	for _, s := range p.Targets {
		statement(t, q, `insert into task_targets(id,task_id,server_id,server_name_snapshot,host_snapshot,port_snapshot,username_snapshot,credential_id_snapshot,fingerprint_snapshot) values($1,$2,$3,$4,'loopback',22,'ops','cred','fixture')`, uuid.NewString(), id, s.ID, s.Name)
	}
	return id, p
}
func status(t *testing.T, q *Queue, id string) string {
	t.Helper()
	var s string
	if e := q.db.QueryRow(q.sql("select status from tasks where id=$1"), id).Scan(&s); e != nil {
		t.Fatal(e)
	}
	return s
}

func TestFencingAndRecovery(t *testing.T) {
	databases(t, func(t *testing.T, a, b *Queue) {
		ctx := t.Context()
		id, p := seedJob(t, a, 2)
		if e := a.own(ctx); e != nil {
			t.Fatal(e)
		}
		if e := b.own(ctx); a.db.Dialect == "sqlite" && !errors.Is(e, ErrOwner) || a.db.Dialect == "postgres" && e != nil {
			t.Fatalf("second owner: %v", e)
		}
		var mu sync.Mutex
		var winner *Queue
		var job *Job
		var wg sync.WaitGroup
		for _, q := range []*Queue{a, b} {
			wg.Go(func() {
				j, e := q.claim(ctx)
				if errors.Is(e, ErrOwner) {
					return
				}
				if e != nil {
					t.Error(e)
					return
				}
				if j != nil {
					mu.Lock()
					defer mu.Unlock()
					if job != nil {
						t.Error("task claimed twice")
					}
					winner = q
					job = j
				}
			})
		}
		wg.Wait()
		if job == nil || job.ID != id {
			t.Fatal("missing claim")
		}
		targets, e := winner.members(ctx, job, p)
		if e != nil {
			t.Fatal(e)
		}
		for i, v := range targets {
			ok, e := winner.admit(ctx, job, v)
			if e != nil || !ok {
				t.Fatal(ok, e)
			}
			step, e := winner.beginStep(ctx, job, v, p.Steps[0], 0, nil)
			if e != nil {
				t.Fatal(e)
			}
			if i == 0 {
				if e = winner.finishTarget(ctx, job, step, "missing-target", success(), success()); !errors.Is(e, ErrLease) {
					t.Fatal("expected missing target to roll back terminal step", e)
				}
				if e = winner.finishTarget(ctx, job, step, v.RowID, success(), success()); e != nil {
					t.Fatal(e)
				}
			}
		}
		stale := &Job{ID: job.ID, Kind: job.Kind, Owner: job.Owner, Attempt: job.Attempt + 1}
		if _, e := winner.renew(ctx, stale); !errors.Is(e, ErrLease) {
			t.Fatal("accepted different attempt", e)
		}
		statement(t, winner, "update tasks set lease_expires_at=0 where id=$1", id)
		if e := winner.receipt(ctx, job, targets[1].RowID, false, success()); !errors.Is(e, ErrLease) {
			t.Fatal("stale receipt", e)
		}
		if e := winner.recover(ctx); e != nil {
			t.Fatal(e)
		}
		if status(t, a, id) != "NEEDS_ATTENTION" {
			t.Fatal("lost uncertain execution")
		}
		var successes, unknown int
		for _, table := range []string{"task_targets", "task_steps"} {
			if e := a.db.QueryRow(a.sql("select sum(case when status='SUCCESS' then 1 else 0 end),sum(case when status='NEEDS_ATTENTION' then 1 else 0 end) from "+table+" where task_id=$1"), id).Scan(&successes, &unknown); e != nil || successes != 1 || unknown != 1 {
				t.Fatal(table, successes, unknown, e)
			}
		}
		if j, e := winner.claim(ctx); e != nil || j != nil {
			t.Fatal("replayed remote command", j, e)
		}
	})
}

func TestRecoveryFollowsEnabledTaskTypes(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		ctx := t.Context()
		if err := q.own(ctx); err != nil {
			t.Fatal(err)
		}
		expired := func(kind, payload, key, owner string) string {
			id, _ := seedJob(t, q, 1)
			statement(t, q, `update tasks set status='RUNNING',lease_expires_at=0,lease_owner=$1,
				task_type=$2,payload_json=$3,idempotency_key=$4 where id=$5`, owner, kind, payload, key, id)
			return id
		}
		const owner = "go-worker/restarted"
		command := expired("COMMAND", "{}", "user-command", owner)
		scheduled := expired("COMMAND", "{}", "operation-schedule:hourly", owner)
		graph := expired("COMMAND", `{"graphModule":true}`, "graph-command", owner)
		nest := expired("COMMAND", "{}", "nest-command", "nest-worker/other")
		download := expired("IMAGE_OPERATION", `{"imageOperation":{"operation":"EXPORT","destination":"DOWNLOAD"}}`, "download", owner)
		pull := expired("IMAGE_OPERATION", `{"imageOperation":{"operation":"PULL"}}`, "pull", owner)
		file := expired("CONFIG_FILE", "{}", "file", owner)
		check := func(recovered, untouched []string) {
			t.Helper()
			if err := q.recover(ctx); err != nil {
				t.Fatal(err)
			}
			for _, id := range recovered {
				if got := status(t, q, id); got != "NEEDS_ATTENTION" {
					t.Errorf("expired task %s: got %s", id, got)
				}
			}
			for _, id := range untouched {
				if got := status(t, q, id); got != "RUNNING" {
					t.Errorf("foreign task %s: got %s", id, got)
				}
			}
		}
		check([]string{command}, []string{scheduled, graph, nest, download, pull, file})
		q.Schedules, q.ImageDownloads = true, true
		check([]string{scheduled, download}, []string{graph, nest, pull, file})
		q.ConfigFiles, q.ImageOperations = true, true
		check([]string{pull, file}, []string{graph, nest})
	})
}

func TestBatchTargetsIndependent(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		id, _ := seedJob(t, q, 10)
		slow := make(chan struct{})
		fast := make(chan struct{})
		var once sync.Once
		dir := t.TempDir()
		h := NewHost(q, func(ctx context.Context, target Target, _ string, emit func([]byte) error, _ func(context.Context) error) Result {
			switch target.Name {
			case "0":
				select {
				case <-slow:
				case <-ctx.Done():
					return cancelled(ctx, "")
				}
			case "1":
				return failed("CONNECTION", "offline")
			case "9":
				once.Do(func() { close(fast) })
			}
			if e := emit([]byte("完成\n")); e != nil {
				return uncertain("日志失败")
			}
			return success()
		}, dir, 1)
		h.tick = 10 * time.Millisecond
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- h.Run(ctx) }()
		select {
		case <-fast:
		case e := <-done:
			t.Fatal("worker exited", e)
		case <-time.After(10 * time.Second):
			t.Fatal("fast host starved")
		}
		cancel()
		close(slow)
		select {
		case e := <-done:
			if e != nil {
				t.Fatal(e)
			}
		case <-time.After(12 * time.Second):
			t.Fatal("drain timed out")
		}
		if status(t, q, id) != "PARTIAL_FAILED" {
			t.Fatal(status(t, q, id))
		}
		var count int
		if e := q.db.QueryRow(q.sql("select count(*) from task_targets where task_id=$1 and status='SUCCESS'"), id).Scan(&count); e != nil || count != 9 {
			t.Fatal(count, e)
		}
		log, e := tasklog.Read(dir, "logs/2026/12/"+id+".log", "", 0, true)
		if e != nil || strings.Count(log.Content, "完成") != 9 {
			t.Fatal(log, e)
		}
	})
}
func TestFrozenChain(t *testing.T) {
	var c Chain
	if e := json.Unmarshal([]byte(`{"nodes":[{"id":"begin","type":"START"},{"id":"platform","type":"CONDITION","fact":"PACKAGE_MANAGER"},{"id":"rpm","name":"rpm","type":"COMMAND","command":"rpm --version"},{"id":"end","type":"END"}],"edges":[{"from":"begin","to":"platform"},{"from":"platform","to":"end"},{"from":"platform","to":"rpm","when":"dnf"},{"from":"rpm","to":"end"}]}`), &c); e != nil {
		t.Fatal(e)
	}
	f, e := facts("os=fedora\napt-get=available\ndnf=available\nprobeComplete=1\n")
	if e != nil {
		t.Fatal(e)
	}
	steps, e := c.resolve(f)
	if e != nil || len(steps) != 1 || steps[0].Key != "rpm" {
		t.Fatal(steps, e)
	}
	if _, e = facts("os=fedora"); e == nil {
		t.Fatal("accepted truncated probe")
	}
}

func TestRecoveryBeforeDispatchAndAfterTargetReceipt(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		ctx := t.Context()
		if e := q.own(ctx); e != nil {
			t.Fatal(e)
		}
		for _, completed := range []bool{false, true} {
			id, p := seedJob(t, q, 1)
			j, e := q.claim(ctx)
			if e != nil || j == nil {
				t.Fatal(e)
			}
			if completed {
				targets, e := q.members(ctx, j, p)
				if e != nil {
					t.Fatal(e)
				}
				b := targets[0]
				ok, e := q.admit(ctx, j, b)
				if !ok || e != nil {
					t.Fatal(e)
				}
				step, e := q.beginStep(ctx, j, b, p.Steps[0], 0, nil)
				if e != nil {
					t.Fatal(e)
				}
				if e = q.receipt(ctx, j, step, true, success()); e != nil {
					t.Fatal(e)
				}
				if e = q.receipt(ctx, j, b.RowID, false, success()); e != nil {
					t.Fatal(e)
				}
			}
			statement(t, q, "update tasks set lease_expires_at=0 where id=$1", id)
			if e = q.recover(ctx); e != nil {
				t.Fatal(e)
			}
			expected := "NEEDS_ATTENTION"
			if completed {
				expected = "SUCCESS"
			}
			if got := status(t, q, id); got != expected {
				t.Fatal(got, expected)
			}
			var pending int
			if e = q.db.QueryRow(q.sql("select count(*) from task_targets where task_id=$1 and status in ('RUNNING','PENDING')"), id).Scan(&pending); e != nil || pending != 0 {
				t.Fatal(pending, e)
			}
		}
	})
}

func TestHostReclaimsSlotWithoutWaitingForPoll(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		seedJob(t, q, 1)
		started := make(chan struct{}, 2)
		resume := make(chan struct{})
		exec := func(ctx context.Context, _ Target, _ string, _ func([]byte) error, _ func(context.Context) error) Result {
			started <- struct{}{}
			select {
			case <-resume:
			case <-ctx.Done():
			}
			return success()
		}
		host := NewHost(q, exec, t.TempDir(), 1)
		host.tick = time.Hour
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- host.Run(ctx) }()
		release := sync.OnceFunc(func() { close(resume) })
		defer func() {
			release()
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()
		awaitDispatch := func() {
			t.Helper()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("expected dispatch before the next polling tick")
			}
		}
		awaitDispatch()
		seedJob(t, q, 1)
		release()
		awaitDispatch()
	})
}

func TestStandaloneReclaimsArchivedPipelineLogs(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		if err := q.own(t.Context()); err != nil {
			t.Fatal(err)
		}
		id, _ := seedJob(t, q, 0)
		key := "logs/1970/01/" + id + ".log"
		statement(t, q, "update tasks set task_type='PIPELINE',log_file_key=$1,deleted_at=1,status='SUCCESS' where id=$2", key, id)
		h := NewHost(q, nil, t.TempDir(), 1)
		if _, err := tasklog.Append(h.dir, key, "", []byte("history")); err != nil {
			t.Fatal(err)
		}
		check := func(standalone bool, expected bool) {
			t.Helper()
			h.CleanAllArchivedLogs = standalone
			if err := h.cleanLogs(t.Context()); err != nil {
				t.Fatal(err)
			}
			var reclaimed bool
			if err := q.db.QueryRow(q.sql("select log_file_key is null from tasks where id=$1"), id).Scan(&reclaimed); err != nil || reclaimed != expected {
				t.Fatal(reclaimed, err)
			}
		}
		check(false, false)
		statement(t, q, "insert into system_settings(key,value_json,updated_at) values($1,'{}',0)", tasklog.RetentionOwner+id)
		check(true, false)
		statement(t, q, "delete from system_settings where key=$1", tasklog.RetentionOwner+id)
		peer, _ := seedJob(t, q, 0)
		statement(t, q, "update tasks set log_file_key=$1 where id=$2", key, peer)
		check(true, false)
		statement(t, q, "update tasks set log_file_key=null where id=$1", peer)
		check(true, true)
	})
}
