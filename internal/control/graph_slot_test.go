package control

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
)

// A forwarded slot is allowed to race the local scan but never to bypass its
// ownership check or advance the occurrence twice.
func checkForwardedSlot(t *testing.T, q *request, id string, due int64) {
	t.Helper()
	a := q.api
	oldVault, oldRunner := a.Vault, a.GraphRunner
	defer func() { a.Vault, a.GraphRunner = oldVault, oldRunner }()
	var err error
	a.Vault, err = secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	a.GraphRunner = a.graphRunner()
	owned := false
	a.GraphRunner.Guard = func(context.Context, *sql.Tx) error {
		if !owned {
			return errors.New("owner changed")
		}
		return nil
	}
	r := chi.NewRouter()
	a.Register(r, map[string]bool{"operation-schedules": true}, "test")
	var rev int64
	if err := q.row("select revision from operation_schedules where id=?", id).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	send := func(at int64, signed bool, want int) {
		t.Helper()
		path := fmt.Sprintf("%soperation-schedules/%s/canvas-slots/%d/%d", prefix, id, rev, at)
		req := httptest.NewRequestWithContext(t.Context(), "POST", path, nil)
		if at == due-1 {
			req.Header.Set("X-Veyops-Slot", "invalid")
		}
		if signed {
			req.Header.Set("X-Veyops-Slot", a.Vault.ScheduleSlot(fmt.Sprintf("%s/%d/%d", id, rev, at)))
		}
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("forwarded slot returned %d, want %d: %s", res.Code, want, res.Body.String())
		}
	}
	send(due, false, 401)
	send(due-1, false, 403)
	send(due+60000, true, 409)
	send(due, true, 409)
	owned = true
	send(due, true, 201)
	send(due, true, 201)
	var n int
	if err := q.row("select count(*) from operation_schedule_runs where schedule_id=?", id).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
