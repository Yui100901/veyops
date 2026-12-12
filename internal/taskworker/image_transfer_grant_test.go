package taskworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
)

func TestAgentImageTransferRevocation(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		ctx := t.Context()
		id, p := seedJob(t, q, 2)
		p.Steps[0].Command = ""
		raw, err := json.Marshal(struct {
			Plan
			Image map[string]any `json:"imageOperation"`
		}{p, map[string]any{"operation": "MIGRATE", "destinationServerIds": []string{p.Targets[1].ID}}})
		if err != nil {
			t.Fatal(err)
		}
		statement(t, q, "update tasks set task_type='IMAGE_OPERATION',payload_json=$1,idempotency_key='ai-action:fixture' where id=$2", string(raw), id)
		q.ImageOperations = true
		revoked := errors.New("agent grant revoked")
		allowed := false
		q.CheckAgentAction = func(_ context.Context, tx *sql.Tx, task string, input []byte) error {
			if tx == nil || task != id || string(input) != string(raw) {
				t.Fatal("incomplete task guard")
			}
			if !allowed {
				return revoked
			}
			return nil
		}
		if err := q.own(ctx); err != nil {
			t.Fatal(err)
		}
		job, err := q.claim(ctx)
		if err != nil || job == nil {
			t.Fatal("claim", job, err)
		}
		bindings, err := q.members(ctx, job, p)
		if err != nil {
			t.Fatal(err)
		}
		h := NewHost(q, nil, t.TempDir(), 1)
		if err := h.admitTogether(ctx, job, bindings); !errors.Is(err, revoked) {
			t.Fatal("admitted revoked transfer", err)
		}
		allowed = true
		h.ImageTransfer = func(ctx context.Context, _ *Job, _ []Binding, verify func(context.Context) error, _ func(Binding, Result) error) error {
			if err := verify(ctx); err != nil {
				t.Fatal("source export", err)
			}
			allowed = false
			return verify(ctx)
		}
		if err := h.runImageTransfer(ctx, job, p, bindings); !errors.Is(err, revoked) {
			t.Fatal("destination accepted revoked transfer", err)
		}
	})
}
