package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerrecreation"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const recoveryLeaseAge = 6 * time.Minute

func recoverable(row object, stamp int64) bool {
	updated, _ := row["updated_at"].(int64)
	age := stamp - updated
	switch row["status"] {
	case "NEEDS_RECOVERY":
		return (row["step"] != "CREATING" && row["step"] != "STOPPING") || age >= 180000
	case "RUNNING", "RESTORING":
		return !strings.HasPrefix(field(row, "lease"), "go-recovery-") && !strings.HasPrefix(field(row, "lease"), "go-replace-") && age > recoveryLeaseAge.Milliseconds()
	}
	return false
}
func recoveryView(row object) (object, error) {
	var summary object
	if e := json.Unmarshal([]byte(field(row, "summary_json")), &summary); e != nil {
		return nil, e
	}
	id := field(row, "id")
	return object{"id": id, "summary": summary, "status": row["status"], "step": row["step"], "candidateId": row["candidate_id"], "backupName": "veyops-previous-" + id, "candidateName": "veyops-next-" + id, "message": row["message"], "canRecover": recoverable(row, now()), "updatedAt": row["updated_at"]}, nil
}
func (a *API) recoveryRoutes(r chi.Router) {
	const path = "servers/{id}/container-recreations"
	a.route(r, "GET", path, 200, operator, func(q *request) (any, error) {
		id := chi.URLParam(q.Request, "id")
		if _, e := uuid.Parse(id); e != nil {
			return nil, reject(400, "服务器 ID 无效")
		}
		where, args := "server_id=?", []any{id}
		if location := q.URL.Query().Get("locationId"); location != "" {
			if q.api.Database.Dialect == "postgres" {
				where += " and cast(summary_json as jsonb)->>'locationId'=?"
			} else {
				where += " and json_extract(summary_json,'$.locationId')=?"
			}
			args = append(args, location)
		}
		open, e := q.rows("select * from container_recreations where "+where+" and status in ('RUNNING','RESTORING','NEEDS_RECOVERY') order by updated_at desc,id", args...)
		if e != nil {
			return nil, e
		}
		done, e := q.rows("select * from container_recreations where "+where+" and status in ('SUCCEEDED','FAILED','RESTORED') order by updated_at desc,id limit 20", args...)
		if e != nil {
			return nil, e
		}
		result := []object{}
		for _, r := range append(open, done...) {
			v, e := recoveryView(r)
			if e != nil {
				return nil, e
			}
			result = append(result, v)
		}
		return result, nil
	})
	a.route(r, "POST", path+"/{receipt}/recover", 201, operator, func(q *request) (any, error) {
		id, server := chi.URLParam(q.Request, "receipt"), chi.URLParam(q.Request, "id")
		for _, s := range []string{id, server} {
			if _, e := uuid.Parse(s); e != nil {
				return nil, reject(400, "无效的执行记录或服务器 ID")
			}
		}
		// Serialize with both the old executor and concurrent Go requests on either database.
		if _, e := q.exec("update container_recreations set status=status where id=? and server_id=?", id, server); e != nil {
			return nil, e
		}
		rows, e := q.rows("select * from container_recreations where id=? and server_id=?", id, server)
		if e != nil {
			return nil, e
		}
		if len(rows) == 0 {
			return nil, reject(404, "重建记录不存在")
		}
		row := rows[0]
		if recoverable(row, now()) {
			lease := "go-recovery-queue-" + uuid.NewString()
			stamp := now()
			_, e = q.exec("update container_recreations set status='RESTORING',lease=?,updated_at=? where id=?", lease, stamp, id)
			if e != nil {
				return nil, e
			}
			if e = q.audit("docker.recreation.recover", "server", server, object{"operation": id}); e != nil {
				return nil, e
			}
			row["lease"] = lease
			row["status"] = "RESTORING"
			row["updated_at"] = stamp
		}
		return recoveryView(row)
	})
}
func (a *API) recoveryRequest(ctx context.Context) *request {
	req, _ := http.NewRequestWithContext(ctx, "GET", "/internal/recovery", nil)
	return &request{Request: req, api: a}
}

// ClaimRecovery runs only under the existing embedded worker's global lease and concurrency budget.
func (a *API) ClaimRecovery(ctx context.Context) (func(context.Context), error) {
	q := a.recoveryRequest(ctx)
	cutoff := now() - recoveryLeaseAge.Milliseconds()
	lease := "go-recovery-run-" + uuid.NewString()
	cond := "status='RESTORING' and (lease like 'go-recovery-queue-%' or (lease like 'go-recovery-delay-%' and updated_at<?) or (lease like 'go-recovery-run-%' and updated_at<?))"
	var id, previous string
	e := q.row("select id,lease from container_recreations where "+cond+" order by updated_at,id limit 1", now()-180000, cutoff).Scan(&id, &previous)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	var claimed string
	e = q.row("update container_recreations set lease=?,updated_at=? where id=? and lease=? and "+cond+" returning id", lease, now(), id, previous, now()-180000, cutoff).Scan(&claimed)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	return func(parent context.Context) { a.recoverContainer(parent, id, lease) }, nil
}
func (a *API) recoverContainer(parent context.Context, id, lease string) {
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	q := a.recoveryRequest(ctx)
	rows, e := q.rows("select * from container_recreations where id=? and status='RESTORING' and lease=?", id, lease)
	if e != nil || len(rows) != 1 {
		return
	}
	row := rows[0]
	server := field(row, "server_id")
	r := dockerrecreation.Receipt{ID: id, CandidateID: field(row, "candidate_id"), Cutover: row["cutover"] == int64(1)}
	var result string
	e = json.Unmarshal([]byte(field(row, "summary_json")), &r.Summary)
	if e == nil && (r.Summary.EngineID != row["engine_id"] || r.Summary.OriginalID != row["container_id"]) {
		e = errors.New("回执身份不一致")
	}
	if e == nil {
		var t []sshTarget
		t, e = q.sshTargets([]string{server})
		if e == nil {
			e = q.withDockerSocket(ctx, t[0], func(dial dockerendpoint.Dial) error {
				c, e := dockerendpoint.Open(t[0].Socket, dial)
				if e != nil {
					return e
				}
				defer c.Close()
				result, e = dockerrecreation.Recover(ctx, dockerrecreation.New(c), r, func(step, candidate string) error {
					fresh, e := q.sshTargets([]string{server})
					if e != nil {
						return e
					}
					if dockerEndpoint(fresh[0]) != dockerEndpoint(t[0]) {
						return errors.New("连接身份已变化")
					}
					var confirmed string
					return q.row("update container_recreations set step=?,candidate_id=coalesce(nullif(?,''),candidate_id),updated_at=? where id=? and status='RESTORING' and lease=? returning id", step, candidate, now(), id, lease).Scan(&confirmed)
				})
				return e
			})
		}
	}
	if parent.Err() != nil {
		return
	} // Leave the lease for reconciliation on the next process.
	status := "RESTORED"
	if e != nil {
		status = "NEEDS_RECOVERY"
		result = "恢复未确认，请核对原引擎、原容器、候选 ID 和最近执行步骤"
		var mismatch *dockerrecreation.Conflict
		if errors.As(e, &mismatch) {
			result = mismatch.Error()
		}
	}
	finish, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer done()
	q = a.recoveryRequest(finish)
	tx, e := a.Database.BeginTx(finish, nil)
	if e != nil {
		return
	}
	defer tx.Rollback()
	q.tx = tx
	var step string
	e = q.row("update container_recreations set status=?,message=?,lease=null,updated_at=? where id=? and lease=? and status='RESTORING' returning step", status, result, now(), id, lease).Scan(&step)
	if e == nil {
		e = q.audit("docker.recreation.result", "server", server, object{"operation": id, "status": status, "step": step, "oldId": r.Summary.OriginalID})
	}
	if e == nil {
		_ = tx.Commit()
	}
}
