package taskworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/serverqueue"
)

func (q *Queue) members(ctx context.Context, j *Job, p Plan) ([]Binding, error) {
	rows, e := q.db.QueryContext(ctx, q.sql("select id,server_id,host_snapshot,port_snapshot,username_snapshot,credential_id_snapshot,fingerprint_snapshot from task_targets where task_id=$1 and status='PENDING'"), j.ID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	pending := map[string]Binding{}
	for rows.Next() {
		var b Binding
		t := &b.Target
		if e = rows.Scan(&b.RowID, &t.ID, &t.Host, &t.Port, &t.Username, &t.CredentialID, &t.HostKeyFingerprint); e != nil {
			return nil, e
		}
		pending[t.ID] = b
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	if len(p.Targets) != len(pending) || len(p.Targets) < 1 || len(p.Targets) > 100 {
		return nil, errors.New("任务目标快照不完整")
	}
	result := make([]Binding, 0, len(p.Targets))
	for _, t := range p.Targets {
		b, ok := pending[t.ID]
		if !ok || b.Target.Host != t.Host || b.Target.Port != t.Port || b.Target.CredentialID != t.CredentialID || b.Target.Username != t.Username || b.Target.HostKeyFingerprint != t.HostKeyFingerprint {
			return nil, errors.New("任务目标身份不匹配")
		}
		delete(pending, t.ID)
		b.Target = t
		result = append(result, b)
	}
	return result, nil
}
func (q *Queue) admit(ctx context.Context, j *Job, b Binding) (bool, error) {
	admitted := false
	e := q.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
		if err := q.checkDispatch(ctx, tx, j); err != nil {
			return err
		}
		if j.commandBatch {
			// A failure can be committed while its goroutine still has
			// not sent the outcome to the dispatch loop.
			var blocked bool
			if e := tx.QueryRowContext(ctx, q.sql(`select exists(select 1 from task_targets where task_id=$1 and
                 (status in ('NEEDS_ATTENTION','TIMED_OUT','CANCELLED') or (status='FAILED' and $2)))`), j.ID, j.stopOnFailure).Scan(&blocked); e != nil {
				return e
			}
			if blocked {
				return errBatchBlocked
			}
		}
		var err error
		admitted, err = q.admitTarget(ctx, tx, j, b)
		return err
	})
	return admitted, e
}

func (q *Queue) admitTarget(ctx context.Context, tx *sql.Tx, j *Job, b Binding) (bool, error) {
	if j.Kind == "GRAPH_MODULE" {
		// q.change already rechecked the queue owner and the run. The row
		// must belong to this node and the admitted server, not a sibling.
		err := one(tx.ExecContext(ctx, q.sql("update task_targets set status='RUNNING',started_at=$1 where id=$2 and task_id=$3 and server_id=$4 and status='PENDING'"), q.now(), b.RowID, j.ID, b.Target.ID))
		return err == nil, err
	}
	// A deleted host may still have task history. Admit its record so it can
	// report a failed identity check without blocking independent targets.
	if _, e := tx.ExecContext(ctx, q.sql("update servers set id=id where id=$1"), b.Target.ID); e != nil {
		return false, e
	}
	limit, e := hostLimit(ctx, tx)
	if e != nil {
		return false, e
	}
	// Under the server lock, claim only the oldest waiter when capacity remains.
	const admit = "update task_targets set status='RUNNING',started_at=$1 where id=$2 and task_id=$3 and status='PENDING'" +
		" and id=(select id from (" + serverqueue.Waiting + ") w where server_id=$4 order by queued_at,id limit 1)" +
		" and (select count(*) from (" + serverqueue.Occupying + ") a where server_id=$4)<$5"
	r, err := tx.ExecContext(ctx, q.sql(admit), q.now(), b.RowID, j.ID, b.Target.ID, limit)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

// Compare the entire endpoint and credential revision before each remote step.
func (q *Queue) credential(ctx context.Context, t Target, vault *secrets.Vault) (map[string]string, error) {
	if t.CredentialNonce == "" || t.HostKeyFingerprint == "" {
		return nil, errors.New("未固定 SSH 身份")
	}
	var v secrets.Envelope
	e := q.db.QueryRowContext(ctx, q.sql(`select c.ciphertext,c.nonce,c.auth_tag from servers s join credentials c on c.id=s.credential_id where s.id=$1 and s.is_active=1 and s.host=$2 and s.port=$3 and s.username=$4 and s.host_key_fingerprint=$5 and c.id=$6 and c.nonce=$7 and c.status='ACTIVE' and c.type in ('SSH_PASSWORD','SSH_KEY')`), t.ID, t.Host, t.Port, t.Username, t.HostKeyFingerprint, t.CredentialID, t.CredentialNonce).Scan(&v.Ciphertext, &v.Nonce, &v.Tag)
	if e != nil {
		return nil, errors.New("SSH 主机或凭据已变化，请重新核对目标")
	}
	return vault.Open(v)
}
func stepKey(index int, name string) string { return fmt.Sprintf("%d:%s", index+1, name) }

func hostLimit(ctx context.Context, tx *sql.Tx) (int, error) {
	var limit struct {
		Max int `json:"maxConcurrentFlowsPerServer"`
	}
	raw := "{}"
	e := tx.QueryRowContext(ctx, "select value_json from system_settings where key='system:execution-defaults'").Scan(&raw)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return 0, e
	}
	if e = json.Unmarshal([]byte(raw), &limit); e != nil {
		return 0, e
	}
	if limit.Max < 1 || limit.Max > 10 {
		limit.Max = 10
	}
	return limit.Max, nil
}
