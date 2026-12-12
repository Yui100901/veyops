package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

type Store struct {
	*sql.DB
	Dialect string
}

// SQLiteFileURL preserves drive letters and escapes reserved URI characters.
func SQLiteFileURL(path string) url.URL {
	path = filepath.ToSlash(path)
	if len(path) >= 2 && path[1] == ':' {
		path = "/" + path
	}
	return url.URL{Scheme: "file", Path: path}
}

func Open(ctx context.Context, dialect, location string, readOnly bool) (*Store, error) {
	var db *sql.DB
	switch dialect {
	case "sqlite":
		p, err := filepath.Abs(location)
		if err != nil {
			return nil, err
		}
		dsn := SQLiteFileURL(p)
		q := url.Values{"_pragma": {"foreign_keys(1)", "busy_timeout(5000)"}}
		if readOnly {
			q.Set("mode", "ro")
			q.Add("_pragma", "query_only(1)")
		} else {
			q.Set("mode", "rwc")
			q.Set("_txlock", "immediate")
			q.Add("_pragma", "journal_mode(WAL)")
			q.Add("_pragma", "synchronous(NORMAL)")
		}
		dsn.RawQuery = q.Encode()
		db, err = sql.Open("sqlite", dsn.String())
		if err != nil {
			return nil, err
		}
		if readOnly {
			db.SetMaxOpenConns(4)
		} else {
			db.SetMaxOpenConns(1)
		}
	case "postgres":
		cfg, err := pgx.ParseConfig(location)
		if err != nil {
			return nil, fmt.Errorf("invalid PostgreSQL configuration")
		}
		if readOnly {
			cfg.RuntimeParams["default_transaction_read_only"] = "on"
		}
		// Pin every pooled connection to its selected schema. An absent table must
		// never resolve to an unrelated schema later in the caller's search_path.
		db = stdlib.OpenDB(*cfg, stdlib.OptionAfterConnect(func(ctx context.Context, c *pgx.Conn) error {
			var schema string
			if err := c.QueryRow(ctx, "select current_schema()").Scan(&schema); err != nil {
				return fmt.Errorf("resolve PostgreSQL schema: %w", err)
			}
			_, err := c.Exec(ctx, "select set_config('search_path',quote_ident($1),false)", schema)
			return err
		}))
		db.SetMaxOpenConns(10)
		db.SetMaxIdleConns(3)
		db.SetConnMaxLifetime(30 * time.Minute)
	default:
		return nil, fmt.Errorf("unsupported database %q", dialect)
	}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db, dialect}, nil
}

// Bind numbers PostgreSQL/SQLite placeholders consistently, including repeated names.
func (s *Store) Bind(query string, names ...string) string {
	replacements := make([]string, 0, len(names)*2)
	for i, name := range names {
		marker := "?"
		if s.Dialect == "postgres" {
			marker = "$"
		}
		replacements = append(replacements, "@"+name, fmt.Sprintf("%s%d", marker, i+1))
	}
	return strings.NewReplacer(replacements...).Replace(query)
}
