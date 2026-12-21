package control

import (
	"database/sql"
	"errors"
	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/google/uuid"
	"testing"
)

func TestDeploymentOrder(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		fixture, _, _ := newScopedRunFixture(t, driver, location)
		ctx, db := t.Context(), fixture.q.api.Database
		step := func(do func(*sql.Tx) error) error {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			if err = do(tx); err != nil {
				return err
			}
			return tx.Commit()
		}
		makeFence := func(key string, n int64) runledger.Fence {
			return runledger.Fence{Baseline: runledger.Baseline{Key: key}, Order: n, Source: "main", Automatic: true}
		}
		acquire := func(f runledger.Fence, id string) error {
			return step(func(tx *sql.Tx) error { return f.Acquire(ctx, tx, id, now()) })
		}
		finish := func(f runledger.Fence, id string, wrote, unknown bool) {
			t.Helper()
			if err := step(func(tx *sql.Tx) error { return f.Finish(ctx, tx, id, now(), wrote, unknown, wrote && !unknown) }); err != nil {
				t.Fatal(err)
			}
		}
		want := func(err, expected error) {
			t.Helper()
			if !errors.Is(err, expected) {
				t.Fatalf("got %v, expected %v", err, expected)
			}
		}
		a, b, c := makeFence("shared", 1), makeFence("shared", 2), makeFence("shared", 3)
		// Different hosts can overlap. On the common host only one process wins.
		result := make(chan error, 1)
		go func() { result <- acquire(c, "C") }()
		bErr, cErr := acquire(b, "B"), <-result
		if (bErr == nil) == (cErr == nil) {
			t.Fatal("expected one owner", bErr, cErr)
		}
		want(acquire(makeFence("other", 1), "A2"), nil)
		if bErr == nil {
			want(cErr, runledger.ErrBusy)
			finish(b, "B", true, false)
			want(acquire(c, "C"), nil)
		} else {
			want(bErr, runledger.ErrOlder)
		}
		want(acquire(c, "C"), nil)
		finish(a, "A", false, false)
		want(c.CheckOwner(ctx, db, "C"), nil)
		finish(c, "C", true, false)
		want(acquire(b, "B"), runledger.ErrOlder)
		want(acquire(a, "A"), runledger.ErrOlder)
		d := makeFence("shared", 4)
		d.Source = "topic"
		want(acquire(d, "D"), runledger.ErrSource)
		d.Ordered = true
		want(acquire(d, "D"), nil)
		finish(d, "D", false, true)
		s, err := runledger.Read(ctx, db, d.Key)
		want(err, nil)
		if !s.Unknown || s.Verified != "C" || s.Applied != "" {
			t.Fatal(s)
		}
		e := makeFence("shared", 5)
		e.Automatic = false
		want(acquire(e, "E"), runledger.ErrUnknown)
		want(step(func(tx *sql.Tx) error { return runledger.Reconcile(ctx, tx, d.Key, "C", s.Revision, now()) }), runledger.ErrChanged)
		want(step(func(tx *sql.Tx) error { return runledger.Reconcile(ctx, tx, d.Key, "D", s.Revision, now()) }), nil)
		want(acquire(e, "E"), nil)
		finish(e, "E", true, false)
		want(acquire(d, "D"), runledger.ErrOlder)
	})
}

func TestIndependentVerificationReceipts(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f, env, _ := newScopedRunFixture(t, driver, location)
		ctx, db := t.Context(), f.q.api.Database
		run := func(key string, order int64, status, check string) string {
			t.Helper()
			body := object{"environmentId": env.ID, "serverId": f.server, "flowId": "start", "version": 1}
			p := f.post(t, "preview", body, 200)
			body["idempotencyKey"], body["expectedConfigurationHash"] = uuid.NewString(), p["configurationHash"]
			id := field(f.post(t, "run", body, 201), "runId")
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			fence := runledger.Fence{Baseline: runledger.Baseline{Key: key}, Order: order, Verification: "probe"}
			if err = fence.Acquire(ctx, tx, id, now()); err != nil {
				t.Fatal(err)
			}
			if _, err = fence.Complete(ctx, tx, id, now(), true, false, status, check); err != nil {
				t.Fatal(err)
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			return id
		}
		a := run("first", 1, "SUCCESS", "SUCCESS")
		b := run("second", 1, "SUCCESS", "SUCCESS")
		c := run("first", 2, "SUCCESS", "SUCCESS")
		d := run("second", 2, "TIMED_OUT", "TIMED_OUT")
		for _, entry := range []struct {
			id, key, status, want string
			current, latest       bool
		}{
			{a, "first", "SUCCESS", "PASSED", false, false}, {b, "second", "SUCCESS", "PASSED", false, true},
			{c, "first", "SUCCESS", "PASSED", true, true}, {d, "second", "TIMED_OUT", "TIMED_OUT", true, false},
		} {
			v, err := f.q.deploymentResult(entry.id, entry.status, entry.key, "probe")
			if err != nil || v.Verification != entry.want || v.Current != entry.current || v.LatestVerified != entry.latest {
				t.Fatalf("%v %+v %v", entry, v, err)
			}
		}
		if r, err := runledger.ReadResult(ctx, db, d); err != nil || r.PreviousVerified != b || r.Restores != "" || r.Unknown {
			t.Fatal(r, err)
		}
	})
}
