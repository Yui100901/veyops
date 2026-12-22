package store

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pressly/goose/v3/database"
)

func migrationDSNs(t *testing.T) map[string]string {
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
	return cases
}

func TestRestoredBatchConstraint(t *testing.T) {
	dsn := migrationDSNs(t)["postgres"]
	if dsn == "" {
		t.Skip("requires VEYOPS_TEST_POSTGRES_URL")
	}
	db, err := Open(t.Context(), "postgres", dsn, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	var check string
	if err = db.QueryRow(`select pg_get_constraintdef(oid) from pg_constraint
		where conrelid='node_action_batches'::regclass and conname='node_action_batches_check'`).Scan(&check); err != nil {
		t.Fatal(err)
	}
	recreate := func(def string) {
		t.Helper()
		if _, err := db.Exec(`alter table node_action_batches drop constraint node_action_batches_check,
			add constraint node_action_batches_check ` + def); err != nil {
			t.Fatal(err)
		}
	}
	recreate(check)
	if err = db.Migrate(t.Context()); err != nil {
		t.Fatal("replayed PostgreSQL constraint rejected", err)
	}
	recreate(strings.Replace(check, "planned <= 100", "planned <= 101", 1))
	if err = db.Migrate(t.Context()); err == nil || !strings.Contains(err.Error(), "schema differs") {
		t.Fatal("modified batch limit must fail schema verification", err)
	}
}

func TestMigration(t *testing.T) {
	ctx := t.Context()
	for driver, dsn := range migrationDSNs(t) {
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
			// A post-baseline schema must never be adopted as a fresh installation.
			if _, err = writer.Exec("insert into system_settings(key,value_json,updated_at) values('wave1-test','{}',1700000000001)"); err != nil {
				t.Fatal(err)
			}

			if _, err = writer.Exec("create table unexpected_table(id integer)"); err != nil {
				t.Fatal(err)
			}
			if err = writer.Migrate(ctx); err == nil {
				t.Fatal("accepted schema drift")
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
			if _, err = writer.Exec("update goose_db_version set version_id=999 where version_id=2"); err != nil {
				t.Fatal(err)
			}
			if err = writer.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "unknown goose") {
				t.Fatalf("accepted unknown ledger: %v", err)
			}
			if _, err = writer.Exec("drop table goose_db_version"); err != nil {
				t.Fatal(err)
			}
			if err = writer.Migrate(ctx); err == nil {
				t.Fatal("accepted upgraded DB without ledger")
			}
			if _, err = writer.Exec("select * from goose_db_version"); err == nil {
				t.Fatal("partial migration after rejection")
			}

		})
	}
}

func TestUpgradeNodeRegistry(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		for driver, dsn := range migrationDSNs(t) {
			t.Run(fmt.Sprintf("%s/kysely-only=%t", driver, legacy), func(t *testing.T) {
				ctx := t.Context()
				db, err := Open(ctx, driver, dsn, false)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				must := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				put := func(s string) { t.Helper(); _, err := db.Exec(s); must(err) }
				check := func(s string, want int) {
					t.Helper()
					var n int
					must(db.QueryRow(s).Scan(&n))
					if n != want {
						t.Fatalf("%s => %d, want %d", s, n, want)
					}
				}
				put(script(driver + ".sql"))
				raw, err := os.ReadFile("testdata/nodes-v1.sql")
				must(err)
				put(string(raw))
				if !legacy {
					dialect := database.DialectSQLite3
					if driver == "postgres" {
						dialect = database.DialectPostgres
					}
					ledger, err := database.NewStore(dialect, "goose_db_version")
					must(err)
					must(ledger.CreateVersionTable(ctx, db))
					for _, v := range []int64{0, 1} {
						must(ledger.Insert(ctx, db, database.InsertRequest{Version: v}))
					}
				}
				put("create table unexpected_table(id integer)")
				if err = db.Migrate(ctx); err == nil {
					t.Fatal("accepted legacy drift")
				}
				put("drop table unexpected_table")
				tx, err := db.Begin()
				must(err)
				if err := db.applyBaseline(ctx, tx); err != nil {
					tx.Rollback()
					t.Fatal(err)
				}
				must(tx.Rollback())
				check("select count(*) from server_group_members", 4)
				if _, err = db.Exec("select * from nodes"); err == nil {
					t.Fatal("partial upgrade")
				}
				for range 2 {
					must(db.Migrate(ctx))
				}
				check("select count(*) from nodes where id=server_id and type_id='server'", 3)
				check("select count(*) from nodes where id='c' and state='REMOVED'", 1)
				check("select count(*) from node_bindings where capability_id='server.exec'", 3)
				check("select count(*) from servers where automatic_execution_credential_nonce is not null and id='a' and automatic_execution_credential_nonce='original'", 1)
				check("select count(*) from servers where automatic_execution_credential_nonce is null", 2)
				check("select count(*) from node_group_members", 3)
				check("select count(*) from server_group_members where (group_id='g' and ((sort_order=0 and server_id='b' and created_at=21) or (sort_order=1 and server_id='a'))) or (group_id='h' and server_id='a')", 3)
				check("select count(*) from server_groups where id='empty' and created_at=20", 1)
				check("select count(*) from configuration_baselines join server_groups g on group_id=g.id where g.id='g' and g.description='old' and version=4", 1)
				check("select count(*) from tasks", 1)
				check(`select count(*) from tasks t join ai_action_proposals p on t.id=p.task_id where p.confirmed_by='user' and t.payload_json='{"frozen":["a","c"]}'`, 1)
				check(`select count(*) from operation_schedules where approved_targets_json='["b","a"]' and next_run_at=123`, 1)
				check("select count(*) from operation_schedule_runs", 0)
				put("update servers set status='OK',last_checked_at=200 where id='a'")
				check("select revision from nodes where id='a'", 1)
				put("update servers set name='new' where id='a'")
				check("select revision from nodes where id='a' and name='new'", 2)
				put("insert into server_group_members(group_id,server_id,created_at) values('empty','b',90)")
				check("select count(*) from node_group_members where group_id='empty' and node_id='b'", 1)
				put("delete from server_group_members where group_id='empty'")
				check("select count(*) from node_group_members where group_id='empty'", 0)
				put("delete from kysely_migration where name='093_git_sources'")
				if err = db.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "Kysely") {
					t.Fatalf("accepted Kysely drift: %v", err)
				}
			})
		}
	}
}
