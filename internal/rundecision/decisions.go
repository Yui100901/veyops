// Package rundecision commits operator decisions independently of worker execution.
package rundecision

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/google/uuid"
)

type Request struct {
	Operation string
	Actor     string
	Project   string
	ID        string
}

// Code distinguishes committed expiry from a database error. Only identifiers leave the process.
type Result struct {
	Code    int      `json:"code"`
	Message string   `json:"message,omitempty"`
	Runs    []string `json:"runs,omitempty"`
}

func Apply(ctx context.Context, db *store.Store, req Request) (Result, error) {
	return ApplyGuarded(ctx, db, req, nil)
}

// ApplyGuarded checks the standalone worker lease inside the transaction
// so a former worker cannot cancel a run after handing the database back.
func ApplyGuarded(ctx context.Context, db *store.Store, req Request, guard func(context.Context, *sql.Tx) error) (Result, error) {
	if req.ID == "" || req.Actor == "" || (req.Operation != "cancel-flow" && req.Operation != "reject-proposal") || (req.Operation == "cancel-flow" && req.Project == "") {
		return Result{Code: 400, Message: "操作参数无效"}, nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback()
	if guard != nil {
		if err := guard(ctx, tx); err != nil {
			return Result{}, err
		}
	}
	query := "select role from users where id=$1 and status='ACTIVE' and must_change_password=0"
	if db.Dialect == "postgres" {
		query += " for share"
	}
	var role string
	err = tx.QueryRowContext(ctx, query, req.Actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{Code: 403, Message: "账号无法执行此操作"}, nil
	}
	if err != nil {
		return Result{}, err
	}
	var result Result
	if req.Operation == "cancel-flow" {
		if role != "ADMIN" && role != "OPERATOR" {
			return Result{Code: 403, Message: "需要运维权限"}, nil
		}
		result, err = cancelFlow(ctx, tx, req)
	} else {
		result, err = RejectProposal(ctx, tx, req.Actor, req.ID)
	}
	if err != nil {
		return Result{}, err
	}
	return result, tx.Commit()
}

func audit(ctx context.Context, tx *sql.Tx, req Request, action, kind string, details map[string]string) error {
	data, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "insert into audit_logs(id,actor_type,user_id,action,resource_type,resource_id,details_json,created_at) values($1,'USER',$2,$3,$4,$5,$6,$7)", uuid.NewString(), req.Actor, action, kind, req.ID, string(data), time.Now().UnixMilli())
	return err
}

func cancelFlow(ctx context.Context, tx *sql.Tx, req Request) (Result, error) {
	projects := map[string]string{req.ID: req.Project}
	queue := []string{req.ID}
	seen := map[string]bool{req.ID: true}
	changed := false
	var active []string
	for i := 0; i < len(queue); i++ {
		id := queue[i]
		// The runner takes the same row lock before advancing or creating a child.
		var status string
		err := tx.QueryRowContext(ctx, "update execution_flow_runs set status=status where id=$1 and project_id=$2 and deleted_at is null returning status", id, projects[id]).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			if i == 0 {
				return Result{Code: 404, Message: "执行记录不存在"}, nil
			}
			continue
		}
		if err != nil {
			return Result{}, err
		}
		switch status {
		case "QUEUED", "WAITING", "RUNNING":
			if _, err = tx.ExecContext(ctx, "update execution_flow_runs set status='CANCEL_REQUESTED' where id=$1", id); err != nil {
				return Result{}, err
			}
			if i == 0 {
				changed = true
			}
			active = append(active, id)
		case "CANCEL_REQUESTED":
			active = append(active, id)
		case "CANCELLED":
			// The first request may have committed and finished before its response arrived.
		default:
			if i == 0 {
				return Result{Code: 409, Message: "执行流已经结束"}, nil
			}
		}
		rows, err := tx.QueryContext(ctx, runledger.Children, id, projects[id])
		if err != nil {
			return Result{}, err
		}
		for rows.Next() {
			var child, childProject string
			if err = rows.Scan(&child, &childProject); err != nil {
				rows.Close()
				return Result{}, err
			}
			if !seen[child] {
				seen[child] = true
				projects[child] = childProject
				queue = append(queue, child)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return Result{}, err
		}
	}
	if changed {
		if err := audit(ctx, tx, req, "execution-flow.cancel", "flow-run", map[string]string{"projectId": req.Project}); err != nil {
			return Result{}, err
		}
	}
	slices.Reverse(active)
	return Result{Code: 200, Runs: active}, nil
}

// RejectProposal applies the decision in the caller's authenticated transaction.
// Commit a non-error result even when its code reports a persisted expiry.
func RejectProposal(ctx context.Context, tx *sql.Tx, actor, id string) (Result, error) {
	req := Request{Actor: actor, ID: id}
	var status string
	var expires int64
	// Serialize with confirmation and re-read the deadline after acquiring the lock.
	err := tx.QueryRowContext(ctx, "update ai_action_proposals set status=status where id=$1 and created_by=$2 returning status,expires_at", req.ID, req.Actor).Scan(&status, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{Code: 404, Message: "操作提案不存在"}, nil
	}
	if err != nil {
		return Result{}, err
	}
	if status == "REJECTED" {
		return Result{Code: 200}, nil
	}
	now := time.Now().UnixMilli()
	if status == "PENDING" && expires <= now {
		if _, err = tx.ExecContext(ctx, "update ai_action_proposals set status='EXPIRED' where id=$1", req.ID); err != nil {
			return Result{}, err
		}
		status = "EXPIRED"
	}
	if status != "PENDING" {
		return Result{Code: 409, Message: "操作提案已处理或过期"}, nil
	}
	if _, err = tx.ExecContext(ctx, "update ai_action_proposals set status='REJECTED',confirmed_by=$1,confirmed_at=$2 where id=$3", req.Actor, now, req.ID); err != nil {
		return Result{}, err
	}
	if err = audit(ctx, tx, req, "ai.proposal.reject", "ai_proposal", map[string]string{}); err != nil {
		return Result{}, err
	}
	return Result{Code: 200}, nil
}
