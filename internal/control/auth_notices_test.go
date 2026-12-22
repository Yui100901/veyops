package control

import (
	"errors"
	"testing"
)

// A second authorized request can wait for the graph lock while the first
// writes a notice under that lock. The user FK must not wait on the second
// request. An actual revocation, however, must serialize with authorization.
func TestAuthorizationNoticeLock(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		if driver != "postgres" {
			t.Skip("PostgreSQL row lock semantics")
		}
		f := newRuleFixture(t, driver, location)
		q := *f.q
		tx, e := q.api.Database.BeginTx(t.Context(), nil)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback()
		q.tx, q.token = tx, f.token
		if e = q.authorize(operator, true); e != nil {
			t.Fatal(e)
		}
		var id string
		if e = f.q.row("select id from users where id='u' for key share nowait").Scan(&id); e != nil {
			t.Fatalf("notice FK blocked: %v", e)
		}
		for _, stmt := range []string{"select id from users where id='u' for no key update nowait", "select id from auth_sessions where id='s' for update nowait"} {
			e = f.q.row(stmt).Scan(&id)
			var state interface{ SQLState() string }
			if !errors.As(e, &state) || state.SQLState() != "55P03" {
				t.Fatalf("revocation lock %s: %v", stmt, e)
			}
		}
	})
}
