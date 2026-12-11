package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/store"
)

func TestCanceledSQLiteReadReleasesWALSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reload.db")
	reader, err := store.Open(t.Context(), "sqlite", path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	writer, err := store.Open(t.Context(), "sqlite", path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err = writer.Exec("create table receipt (version integer); insert into receipt values (0)"); err != nil {
		t.Fatal(err)
	}
	// A wide result increases the interval between SQLite stepping the first row and
	// database/sql taking ownership of the cursor, as when an HTTP read is canceled.
	query := "select " + strings.Repeat("version,", 511) + "version from receipt"
	for attempt := 1; attempt <= 80; attempt++ {
		ctx, cancel := context.WithCancel(t.Context())
		timer := time.AfterFunc(time.Duration(100+attempt%10*35)*time.Microsecond, cancel)
		rows, err := reader.QueryContext(ctx, query)
		if err == nil {
			err = rows.Close()
		}
		timer.Stop()
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if _, err = writer.Exec("update receipt set version=?", attempt); err != nil {
			t.Fatal(err)
		}
		var version int
		if err = reader.QueryRow("select version from receipt").Scan(&version); err != nil || version != attempt {
			t.Fatalf("after external commit %d, got version %d: %v", attempt, version, err)
		}
	}
	var busy, frames, checkpointed int
	if err := writer.QueryRow("pragma wal_checkpoint(passive)").Scan(&busy, &frames, &checkpointed); err != nil {
		t.Fatal(err)
	}
	if busy != 0 || frames != checkpointed {
		t.Fatalf("canceled reads pinned the WAL: busy=%d frames=%d checkpointed=%d", busy, frames, checkpointed)
	}
}
