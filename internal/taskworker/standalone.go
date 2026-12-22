package taskworker

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// A standalone host owns subscriptions and schedulers in addition to task
// rows. PostgreSQL row locks alone cannot prevent two MQTT consumers from
// observing the same topic. Keep a dedicated session across the entire
// lifetime of this host, scoped to the database and pinned schema.
type standaloneLease struct {
	conn *sql.Conn
	pid  int
}

const hostKey = "hashtext(current_database()||':veyops:standalone'),hashtext(current_schema())"

func (q *Queue) ReserveStandalone(ctx context.Context) (func(), error) {
	if q.reserved != nil {
		return nil, errors.New("standalone host already reserved")
	}
	s := &standaloneLease{}
	if q.db.Dialect == "postgres" {
		conn, e := q.db.Conn(ctx)
		if e != nil {
			return nil, e
		}
		var ok bool
		if e = conn.QueryRowContext(ctx, "select pg_backend_pid(),pg_try_advisory_lock("+hostKey+")").Scan(&s.pid, &ok); e != nil || !ok {
			_ = conn.Close()
			if e != nil {
				return nil, e
			}
			return nil, errors.New("another standalone host owns this PostgreSQL schema")
		}
		s.conn = conn
	} else if e := q.own(ctx); e != nil {
		return nil, e
	}
	q.reserved = s
	return func() {
		timeout, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if s.conn != nil {
			_, _ = s.conn.ExecContext(timeout, "select pg_advisory_unlock("+hostKey+")")
			_ = s.conn.Close()
		} else {
			_ = q.release(timeout)
		}
	}, nil
}

func (s *standaloneLease) valid(ctx context.Context, tx *sql.Tx) error {
	if s == nil || s.conn == nil {
		return nil
	}
	var ok bool
	e := tx.QueryRowContext(ctx, `select exists(select 1 from pg_locks where locktype='advisory' and pid=$1
 and classid=hashtext(current_database()||':veyops:standalone')::oid and objid=hashtext(current_schema())::oid
 and objsubid=2 and granted)`, s.pid).Scan(&ok)
	if e == nil && !ok {
		return ErrLease
	}
	return e
}
