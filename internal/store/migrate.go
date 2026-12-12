package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"fmt"
	"regexp"
	"strings"

	"github.com/pressly/goose/v3/database"
)

//go:embed baseline/*
var baseline embed.FS

func script(name string) string {
	b, err := baseline.ReadFile("baseline/" + name)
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

// Migrate installs or adopts the frozen Kysely schema in a single locked transaction.
func (s *Store) Migrate(ctx context.Context) error {
	tx, err := s.BeginTx(ctx, nil)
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
	shape, err := lines(ctx, tx, script("shape-"+s.Dialect+".sql"))
	if err != nil {
		return err
	}
	// Four legacy defaults were stamped with Date.now() when each installation migrated.
	shape = legacyTimeDefault.ReplaceAllString(shape, "${1}1000000000000")
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(shape)))
	if digest != strings.TrimSpace(script(s.Dialect+".sha256")) {
		return fmt.Errorf("%s schema differs from frozen baseline (fingerprint %s)", s.Dialect, digest)
	}
	ledger, err := database.NewStore(dialect, "goose_db_version")
	if err != nil {
		return err
	}
	if strings.Contains("\n"+names, "\ngoose_db_version\n") {
		versions, err := ledger.ListMigrations(ctx, tx)
		if err != nil {
			return err
		}
		if len(versions) != 2 || versions[0].Version != 1 || !versions[0].IsApplied || versions[1].Version != 0 || !versions[1].IsApplied {
			return fmt.Errorf("unknown goose migration ledger")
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
	return nil
}
