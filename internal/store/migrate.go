package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/pressly/goose/v3/database"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

//go:embed baseline/* migrations/*
var baseline embed.FS

func script(name string) string {
	return schemaSQL("baseline/" + name)
}

func schemaSQL(path string) string {
	b, err := baseline.ReadFile(path)
	if err != nil {
		panic(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

var legacyTimeDefault = regexp.MustCompile(`(?m)(^col:(?:service_)?environment_variables:(?:created_at|updated_at):bigint:true:'|"(?:created_at|updated_at)" bigint default )\d{13}`)

func lines(ctx context.Context, tx *sql.Tx, query string) (string, error) {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var out strings.Builder
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return "", err
		}
		out.WriteString(s)
		out.WriteByte('\n')
	}
	return out.String(), rows.Err()
}

// SQLite takes the write lock at BEGIN IMMEDIATE. Applying all revisions on
// a slow disk can outlast one normal busy timeout. Only wait for contention
// before any schema statement runs. Never replay DDL or a commit.
func (s *Store) beginMigration(ctx context.Context) (*sql.Tx, error) {
	if s.Dialect != "sqlite" {
		return s.BeginTx(ctx, nil)
	}
	until := time.Now().Add(30 * time.Second)
	for {
		tx, err := s.BeginTx(ctx, nil)
		var busy *sqlite.Error
		if !errors.As(err, &busy) || busy.Code()&0xff != sqlite3.SQLITE_BUSY {
			return tx, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !time.Now().Before(until) {
			return nil, fmt.Errorf("acquire SQLite migration lock: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Migrate adopts the frozen Kysely schema, verifies the installed version and
// applies any newer migrations in the same locked transaction.
func (s *Store) Migrate(ctx context.Context) error {
	tx, err := s.beginMigration(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.applyBaseline(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) applyBaseline(ctx context.Context, tx *sql.Tx) error {
	var err error
	objects := "select name from sqlite_schema where type='table' and name not like 'sqlite_%'"
	dialect := database.DialectSQLite3
	if s.Dialect == "postgres" {
		if _, err = tx.ExecContext(ctx, "select pg_advisory_xact_lock(hashtext(current_database()),hashtext(current_schema()))"); err != nil {
			return err
		}
		objects = "select tablename from pg_tables where schemaname=current_schema()"
		dialect = database.DialectPostgres
	} else if _, err = tx.ExecContext(ctx, "pragma defer_foreign_keys=on"); err != nil {
		return err
	}
	names, err := lines(ctx, tx, objects)
	if err != nil {
		return err
	}
	if names == "" {
		if _, err = tx.ExecContext(ctx, script(s.Dialect+".sql")); err != nil {
			return fmt.Errorf("initialize schema: %w", err)
		}
	}
	versions, err := lines(ctx, tx, "select name from kysely_migration order by name")
	if err != nil {
		return fmt.Errorf("read legacy ledger: %w", err)
	}
	if versions != script("versions.txt") {
		return fmt.Errorf("Kysely migration history differs from the frozen baseline")
	}
	ledger, err := database.NewStore(dialect, "goose_db_version")
	if err != nil {
		return err
	}
	installed := 1
	if strings.Contains("\n"+names, "\ngoose_db_version\n") {
		history, err := ledger.ListMigrations(ctx, tx)
		if err != nil {
			return err
		}
		installed = len(history) - 1
		if installed < 1 || installed > len(increments)+1 {
			return fmt.Errorf("unknown goose migration ledger")
		}
		for i, v := range history {
			if v.Version != int64(installed-i) || !v.IsApplied {
				return fmt.Errorf("unknown goose migration ledger")
			}
		}
	} else {
		if err = ledger.CreateVersionTable(ctx, tx); err != nil {
			return err
		}
		for _, v := range []int64{0, 1} {
			if err = ledger.Insert(ctx, tx, database.InsertRequest{Version: v}); err != nil {
				return err
			}
		}
	}
	if err := s.verifyShape(ctx, tx, installed); err != nil {
		return err
	}
	for version := installed + 1; version <= len(increments)+1; version++ {
		for _, file := range increments[version-2] {
			path := "migrations/" + strings.ReplaceAll(file, "{dialect}", s.Dialect) + ".sql"
			if _, err := tx.ExecContext(ctx, schemaSQL(path)); err != nil {
				return fmt.Errorf("migration %d (%s): %w", version, path, err)
			}
		}
		if err := s.verifyShape(ctx, tx, version); err != nil {
			return err
		}
		if err := ledger.Insert(ctx, tx, database.InsertRequest{Version: int64(version)}); err != nil {
			return err
		}
	}
	return nil
}

// Append only. The index is offset by the frozen version (1) and the
// initial Goose row (0). Each step has its own two reviewed fingerprints.
var increments = [][]string{
	{"002-nodes", "002-{dialect}"},
	{"003-{dialect}"},
	{"004-node-gateways"},
	{"005-node-reports"},
	{"006-node-actions"},
	{"007-node-retries"},
	{"008-node-endpoints"},
	{"009-project-grants"},
	{"010-device-messages"},
	{"011-node-property-observations"},
	{"012-resource-events"},
	{"013-resource-logs"},
	{"014-node-batches"},
	{"015-resource-alerts"},
	{"016-property-rules"},
	{"017-flow-event-starts"},
	{"018-project-workspaces"},
	{"019-project-scenes"},
	{"020-project-operations"},
	{"021-module-changes"},
}

func (s *Store) verifyShape(ctx context.Context, tx *sql.Tx, version int) error {
	shape, err := lines(ctx, tx, script("shape-"+s.Dialect+".sql"))
	if err != nil {
		return err
	}
	// Four legacy defaults were stamped with Date.now() when each installation migrated.
	shape = legacyTimeDefault.ReplaceAllString(shape, "${1}1000000000000")
	want := script(s.Dialect + ".sha256")
	if version > 1 {
		want = schemaSQL(fmt.Sprintf("migrations/%03d-%s.sha256", version, s.Dialect))
		if s.Dialect == "postgres" {
			// In migration 014, BETWEEN is expanded into a nested AND. On
			// replaying pg_dump's SQL PostgreSQL flattens the first AND.
			// Match the entire restored constraint, including all limits, so
			// genuine changes still fail the published fingerprint.
			if version >= 14 {
				const key = "\nkey:node_action_batches:node_action_batches_check:CHECK ("
				const limits = " AND (first_position >= 0) AND ((first_position + planned) <= 100) AND ((success_percent >= 1) AND (success_percent <= 100))))\n"
				const bounds = "(planned >= 1) AND (planned <= 100)"
				shape = strings.Replace(shape, key+"("+bounds+limits, key+"(("+bounds+")"+limits, 1)
			}
			objects, err := lines(ctx, tx, schemaSQL("migrations/objects-postgres.sql"))
			if err != nil {
				return err
			}
			shape += objects
		}
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(shape)))
	if digest != strings.TrimSpace(want) {
		return fmt.Errorf("%s schema differs from version %d (fingerprint %s)", s.Dialect, version, digest)
	}
	return nil
}
