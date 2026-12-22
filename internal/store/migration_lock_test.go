package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// One upgrader may hold the immediate transaction for longer than the
// application's normal busy timeout. Shorten that per-connection timeout
// in this fixture so the contention and cancellation paths run every time.
func TestSQLiteMigrationLock(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "migration-lock.db")
	open := func() *Store {
		db, err := Open(ctx, "sqlite", path, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	owner, waiting := open(), open()
	if _, err := waiting.Exec("pragma busy_timeout=1"); err != nil {
		t.Fatal(err)
	}
	lock, err := owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()

	deadline, cancel := context.WithTimeout(ctx, 180*time.Millisecond)
	defer cancel()
	if err = waiting.Migrate(deadline); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting for another migrator should respect cancellation: %v", err)
	}
	if _, err := lock.Exec("select * from goose_db_version"); err == nil {
		t.Fatal("waiter wrote a ledger while another writer owned the database")
	}

	result := make(chan error, 1)
	go func() { result <- waiting.Migrate(ctx) }()
	select {
	case err := <-result:
		t.Fatalf("migrator returned while the lock was still held: %v", err)
	case <-time.After(120 * time.Millisecond):
	}
	if err = lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = <-result; err != nil {
		t.Fatal(err)
	}
	var n int
	if err = waiting.QueryRow("pragma busy_timeout").Scan(&n); err != nil || n != 1 {
		t.Fatalf("changed normal write timeout: %d %v", n, err)
	}
	if err = owner.QueryRow("select count(*) from goose_db_version").Scan(&n); err != nil || n != len(increments)+2 {
		t.Fatalf("unexpected migration count: %d %v", n, err)
	}
}
