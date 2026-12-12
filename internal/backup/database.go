package backup

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/jackc/pgx/v5"
	"modernc.org/sqlite"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

func sqliteCheck(ctx context.Context, path string) error {
	s, e := store.Open(ctx, "sqlite", path, true)
	if e != nil {
		return e
	}
	defer s.Close()
	var ledger int
	if e = s.QueryRowContext(ctx, "select count(*) from kysely_migration").Scan(&ledger); e != nil || ledger == 0 {
		return errors.New("not a Veyops database")
	}
	var result string
	if e = s.QueryRowContext(ctx, "pragma quick_check").Scan(&result); e != nil || result != "ok" {
		return errors.New("SQLite quick_check failed")
	}
	rows, e := s.QueryContext(ctx, "pragma foreign_key_check")
	if e != nil {
		return e
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("SQLite foreign key check failed")
	}
	return rows.Err()
}
func sqliteSnapshot(ctx context.Context, source, out string) error {
	s, e := store.Open(ctx, "sqlite", source, true)
	if e != nil {
		return e
	}
	defer s.Close()
	conn, e := s.Conn(ctx)
	if e != nil {
		return e
	}
	defer conn.Close()
	u := store.SQLiteFileURL(out)
	e = conn.Raw(func(c any) (err error) {
		b, e := c.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		}).NewBackup(u.String())
		if e != nil {
			return e
		}
		defer func() { err = errors.Join(err, b.Finish()) }()
		for {
			if e = ctx.Err(); e != nil {
				return e
			}
			more, e := b.Step(256)
			if e != nil || !more {
				return e
			}
		}
	})
	if e != nil {
		return e
	}
	return sqliteCheck(ctx, out)
}
func schemaInfo(ctx context.Context, dsn string) (name string, occupied, migrated bool, err error) {
	db, e := store.Open(ctx, "postgres", dsn, true)
	if e != nil {
		return "", false, false, e
	}
	defer db.Close()
	err = db.QueryRowContext(ctx, `select n.nspname,exists(select 1 from pg_class c where c.relnamespace=n.oid) or exists(select 1 from pg_proc p where p.pronamespace=n.oid) or exists(select 1 from pg_type t where t.typnamespace=n.oid),exists(select 1 from pg_class c where c.relnamespace=n.oid and c.relname='kysely_migration') from pg_namespace n where n.nspname=current_schema()`).Scan(&name, &occupied, &migrated)
	return
}
func tool(ctx context.Context, name, dsn string, args ...string) ([]byte, error) {
	binary := os.Getenv("VEYOPS_" + strings.ToUpper(name))
	if binary == "" {
		binary = name
	}
	env := []string{}
	for _, k := range []string{"PATH", "HOME", "SystemRoot", "WINDIR", "LANG", "LC_ALL", "PGSSLROOTCERT", "PGSSLCERT", "PGSSLKEY", "PGPASSFILE", "PGPASSWORD"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if dsn != "" {
		u, e := url.Parse(dsn)
		if e != nil || u.Host == "" {
			return nil, errors.New("invalid PostgreSQL URL")
		}
		v := u.Query()
		pw := v.Get("password")
		v.Del("password")
		if u.User != nil {
			if s, ok := u.User.Password(); ok && pw == "" {
				pw = s
			}
			u.User = url.User(u.User.Username())
		}
		if pw != "" {
			env = append(env, "PGPASSWORD="+pw)
		}
		u.RawQuery = strings.ReplaceAll(v.Encode(), "+", "%20")
		args = append([]string{"--no-password", "--dbname", u.String()}, args...)
	}
	cmd := transport.Command(ctx, binary, args...)
	cmd.Env = env
	b, e := cmd.Output()
	if e != nil {
		return nil, errors.New(name + " failed; check compatible PostgreSQL client, database access and disk space")
	}
	return b, nil
}
func snapshot(ctx context.Context, c Config, out string) (Database, []appEntry, error) {
	d := Database{Client: c.Client}
	location := c.Location
	if c.Client == "sqlite" {
		if err := sqliteSnapshot(ctx, c.Location, out); err != nil {
			return d, nil, err
		}
		location = out
	} else {
		name, _, migrated, err := schemaInfo(ctx, c.Location)
		if err != nil {
			return d, nil, err
		}
		if !migrated {
			return d, nil, errors.New("source schema is not a Veyops database")
		}
		d.Schema = name
	}
	db, err := store.Open(ctx, c.Client, location, true)
	if err != nil {
		return d, nil, err
	}
	defer db.Close()
	var opts *sql.TxOptions
	if c.Client == "postgres" {
		opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return d, nil, err
	}
	defer tx.Rollback()
	apps, err := appCatalog(ctx, tx)
	if err != nil {
		return d, nil, err
	}
	if c.Client == "postgres" {
		// Use the same snapshot for the catalogue and the dump. Packages
		// registered while pg_dump is running belong to the next backup.
		var token string
		if err = tx.QueryRowContext(ctx, "select pg_export_snapshot() where current_schema()=$1", d.Schema).Scan(&token); err != nil {
			return d, nil, err
		}
		_, err = tool(ctx, "pg_dump", c.Location, "--snapshot", token, "--format=custom", "--strict-names", "--no-privileges", "--no-tablespaces", "--schema", pgx.Identifier{d.Schema}.Sanitize(), "--file", out)
	}
	return d, apps, err
}

var schemaEntry = regexp.MustCompile(`^\d+; \d+ \d+ SCHEMA - `)

func restorePG(ctx context.Context, c Config, m Manifest, stage string) error {
	schema, occupied, _, e := schemaInfo(ctx, c.Location)
	if e != nil {
		return e
	}
	if schema != m.Database.Schema || occupied {
		return errors.New("restore requires an empty schema with the original name")
	}
	archive := filepath.Join(stage, "database.dump")
	entries, e := tool(ctx, "pg_restore", "", "--list", archive)
	if e != nil {
		return e
	}
	var out bytes.Buffer
	scanner := bufio.NewScanner(bytes.NewReader(entries))
	for scanner.Scan() {
		line := scanner.Text()
		if !schemaEntry.MatchString(line) {
			out.WriteString(line + "\n")
		}
	}
	if e = scanner.Err(); e != nil {
		return e
	}
	list := filepath.Join(stage, "restore.list")
	if e = os.WriteFile(list, out.Bytes(), 0600); e != nil {
		return e
	}
	_, e = tool(ctx, "pg_restore", c.Location, "--single-transaction", "--no-owner", "--no-privileges", "--no-tablespaces", "--use-list", list, archive)
	return e
}
