package store

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestMigration(t *testing.T) {
	ctx := context.Background()
	cases := map[string]string{"sqlite": filepath.Join(t.TempDir(), "test.db")}
	if dsn := os.Getenv("VEYOPS_TEST_POSTGRES_URL"); dsn != "" {
		admin, err := Open(ctx, "postgres", dsn, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { admin.Close() })
		schema := fmt.Sprintf("wave1_%d", time.Now().UnixNano())
		if _, err = admin.Exec("create schema " + schema); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { admin.Exec("drop schema " + schema + " cascade") })
		u, _ := url.Parse(dsn)
		q := u.Query()
		q.Set("options", "-c search_path="+schema)
		u.RawQuery = q.Encode()
		cases["postgres"] = u.String()
	}
	for driver, dsn := range cases {
		t.Run(driver, func(t *testing.T) {
			writer, err := Open(ctx, driver, dsn, false)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Close()
			other, err := Open(ctx, driver, dsn, false)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			// Emulate failure after DDL and both version inserts but before commit.
			pending, err := writer.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err = writer.applyBaseline(ctx, pending); err != nil {
				pending.Rollback()
				t.Fatal(err)
			}
			if err = pending.Rollback(); err != nil {
				t.Fatal(err)
			}
			if _, err = writer.Exec("select * from goose_db_version"); err == nil {
				t.Fatal("rollback retained the ledger")
			}
			var wg sync.WaitGroup
			errs := make(chan error, 2)
			for _, db := range []*Store{writer, other} {
				wg.Go(func() { errs <- db.Migrate(ctx) })
			}
			wg.Wait()
			close(errs)
			for e := range errs {
				if e != nil {
					t.Fatal(e)
				}
			}
			if driver == "postgres" {
				var leak bool
				if err := writer.QueryRow("select to_regclass('public.goose_db_version') is not null").Scan(&leak); err != nil || leak {
					t.Fatal("public schema polluted", err)
				}
			}
			// A populated Kysely database can be adopted without recreating its business rows.
			if _, err = writer.Exec("insert into system_settings(key,value_json,updated_at) values('wave1-test','{}',1700000000001)"); err != nil {
				t.Fatal(err)
			}
			if _, err = writer.Exec("drop table goose_db_version"); err != nil {
				t.Fatal(err)
			}
			if _, err = writer.Exec("create table unexpected_table(id integer)"); err != nil {
				t.Fatal(err)
			}
			if err = writer.Migrate(ctx); err == nil {
				t.Fatal("accepted schema drift")
			}
			if _, err = writer.Exec("select * from goose_db_version"); err == nil {
				t.Fatal("partially adopted invalid schema")
			}
			if _, err = writer.Exec("drop table unexpected_table"); err != nil {
				t.Fatal(err)
			}
			if err = writer.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			tx, err := writer.Begin()
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec("delete from system_settings where key='wave1-test'"); err != nil {
				t.Fatal(err)
			}
			if err = tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			ro, err := Open(ctx, driver, dsn, true)
			if err != nil {
				t.Fatal(err)
			}
			defer ro.Close()
			var n int64
			if err = ro.QueryRow("select updated_at from system_settings where key='wave1-test'").Scan(&n); err != nil || n != 1700000000001 {
				t.Fatal(n, err)
			}
			if _, err = ro.Exec("delete from system_settings"); err == nil {
				t.Fatal("shadow connection can write")
			}
		})
	}
}
