package taskworker

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/Yui100901/veyops/internal/store"
	"os"
	"os/exec"
	"testing"
	"time"
)

// The parent terminates this fixture without running any worker cleanup.
func TestCrashWorkerFixture(t *testing.T) {
	loc := os.Getenv("VEYOPS_TEST_CRASH_LEDGER")
	if loc == "" {
		t.Skip("child-process fixture")
	}
	ctx := t.Context()
	db, e := store.Open(ctx, os.Getenv("VEYOPS_TEST_CRASH_DRIVER"), loc, false)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	q := NewQueue(db)
	if e = q.own(ctx); e != nil {
		t.Fatal(e)
	}
	j, e := q.claim(ctx)
	if e != nil || j == nil {
		t.Fatal("claim", e)
	}
	phase := os.Getenv("VEYOPS_TEST_CRASH_PHASE")
	if phase != "claimed" {
		var p Plan
		if e = json.Unmarshal(j.Raw, &p); e != nil {
			t.Fatal(e)
		}
		targets, e := q.members(ctx, j, p)
		if e != nil {
			t.Fatal(e)
		}
		b := targets[0]
		ok, e := q.admit(ctx, j, b)
		if !ok || e != nil {
			t.Fatal("admission", e)
		}
		step, e := q.beginStep(ctx, j, b, p.Steps[0], 0, nil)
		if e != nil {
			t.Fatal(e)
		}
		if phase == "receipted" {
			if e = q.receipt(ctx, j, step, true, success()); e != nil {
				t.Fatal(e)
			}
			if e = q.receipt(ctx, j, b.RowID, false, success()); e != nil {
				t.Fatal(e)
			}
		}
	}
	fmt.Println(j.ID)
	time.Sleep(time.Minute)
	t.Fatal("parent did not terminate fixture")
}
func TestRecoveryAfterProcessTermination(t *testing.T) {
	databasesAt(t, func(t *testing.T, q, _ *Queue, loc string) {
		for _, phase := range []string{"claimed", "running", "receipted"} {
			t.Run(phase, func(t *testing.T) {
				ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
				defer stop()
				id, _ := seedJob(t, q, 1)
				child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCrashWorkerFixture$")
				child.Env = append(os.Environ(), "VEYOPS_TEST_CRASH_LEDGER="+loc, "VEYOPS_TEST_CRASH_DRIVER="+q.db.Dialect, "VEYOPS_TEST_CRASH_PHASE="+phase)
				stdout, e := child.StdoutPipe()
				if e != nil {
					t.Fatal(e)
				}
				if e = child.Start(); e != nil {
					t.Fatal(e)
				}
				ready := bufio.NewScanner(stdout)
				observed := false
				for ready.Scan() {
					if ready.Text() == id {
						observed = true
						break
					}
				}
				killErr := child.Process.Kill()
				waitErr := child.Wait()
				if !observed || killErr != nil || waitErr == nil {
					t.Fatal("failed to terminate at durable checkpoint", observed, killErr, waitErr)
				}
				statement(t, q, "update tasks set lease_expires_at=0 where id=$1", id)
				if q.db.Dialect == "sqlite" {
					statement(t, q, "update system_settings set updated_at=0 where key=$1", ownerKey)
				}
				if e = q.own(ctx); e != nil {
					t.Fatal(e)
				}
				defer q.release(ctx)
				if e = q.recover(ctx); e != nil {
					t.Fatal(e)
				}
				expected := "NEEDS_ATTENTION"
				if phase == "receipted" {
					expected = "SUCCESS"
				}
				if got := status(t, q, id); got != expected {
					t.Fatal(got, expected)
				}
				if again, e := q.claim(ctx); again != nil || e != nil {
					t.Fatal("replayed after crash", again, e)
				}
			})
		}
	})
}
