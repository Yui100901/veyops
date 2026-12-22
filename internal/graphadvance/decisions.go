package graphadvance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Yui100901/veyops/internal/deliveryexec"
	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/google/uuid"
)

// CheckCancelTx locks and validates a complete tree in the operator's
// transaction before any cancellation is recorded. A parent is locked before
// discovering its children, matching the original runner's dispatch order.
func (r *Runner) CheckCancelTx(ctx context.Context, tx *sql.Tx, project, id string) (int, string, error) {
	if project == "" || id == "" {
		return 400, "操作参数无效", nil
	}
	projects := map[string]string{id: project}
	batch := []string{id}
	seen := map[string]bool{id: true}
	for i := 0; i < len(batch); i++ {
		next := batch[i]
		run, err := r.load(ctx, tx, next, projects[next])
		if errors.Is(err, sql.ErrNoRows) {
			return 404, "执行记录不存在", nil
		}
		if errors.Is(err, ErrUnsupported) {
			return 409, ErrUnsupported.Error(), nil
		}
		if err != nil {
			return 0, "", err
		}
		if next == id && !run.active() && run.status != "CANCELLED" {
			return 409, "执行流已经结束", nil
		}
		rows, err := tx.QueryContext(ctx, runledger.Children, next, run.project)
		if err != nil {
			return 0, "", err
		}
		children := map[string]bool{}
		for rows.Next() {
			var child, childProject string
			if err = rows.Scan(&child, &childProject); err != nil {
				rows.Close()
				return 0, "", err
			}
			if seen[child] {
				rows.Close()
				return 409, ErrUnsupported.Error(), nil
			}
			seen[child] = true
			children[child] = true
			projects[child] = childProject
			batch = append(batch, child)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return 0, "", err
		}
		for _, n := range run.nodes {
			if n.child.Valid && !children[n.child.String] {
				return 409, ErrUnsupported.Error(), nil
			}
		}
	}
	return 200, "", nil
}

func deadline(node object, started int64) int64 {
	timeout := seconds(obj(node["approval"])["timeoutSeconds"], 604800)
	if timeout == 0 {
		timeout = 86400
	}
	return started + timeout*1000
}

func (n *nodeRun) waitingOutput() (object, error) {
	out := object{}
	if n.output.Valid && (json.Unmarshal([]byte(n.output.String), &out) != nil || out == nil) {
		return nil, ErrUnsupported
	}
	return out, nil
}

func (run *execution) audit(ctx context.Context, tx *sql.Tx, now int64, actor, action string, details object) error {
	kind := "USER"
	if actor == "" {
		kind = "SYSTEM"
	}
	raw, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `insert into audit_logs(id,actor_type,user_id,action,resource_type,resource_id,details_json,created_at)
  values($1,$2,$3,$4,'flow-run',$5,$6,$7)`, uuid.NewString(), kind, sql.NullString{String: actor, Valid: actor != ""}, action, run.id, string(raw), now)
	return err
}

func (run *execution) expire(ctx context.Context, tx *sql.Tx, n *nodeRun, expires, now int64) error {
	output, err := n.waitingOutput()
	if err != nil {
		return err
	}
	output["decision"], output["expiresAt"], output["decidedAt"] = "EXPIRED", expires, now
	if err = n.write(ctx, tx, "TIMED_OUT", "审批等待已超时。", output, n.started, millis(now), nil); err != nil {
		return err
	}
	return run.audit(ctx, tx, now, "", "execution-flow.approval.expired", object{"nodeId": n.key, "expiresAt": expires})
}

// Decide rechecks the actor and holds the same run lock used by cancellation
// and worker recovery. A 409 reporting expiry is returned only after commit.
func (r *Runner) Decide(ctx context.Context, actor, project, id, node, decision, expected string) (int, string, error) {
	if project == "" || id == "" || actor == "" || (decision != "APPROVE" && decision != "REJECT") {
		return 400, "审批请求无效", nil
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback()
	query := "select role from users where id=$1 and status='ACTIVE' and must_change_password=0"
	if r.db.Dialect == "postgres" {
		query += " for share"
	}
	var role string
	err = tx.QueryRowContext(ctx, query, actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) || err == nil && role != "ADMIN" {
		return 403, "管理员审批权限已失效", nil
	}
	if err != nil {
		return 0, "", err
	}
	run, err := r.load(ctx, tx, id, project)
	if errors.Is(err, sql.ErrNoRows) {
		return 404, "执行记录不存在", nil
	}
	if errors.Is(err, ErrUnsupported) {
		return 409, ErrUnsupported.Error(), nil
	}
	if err != nil {
		return 0, "", err
	}
	if !run.active() || run.status == "CANCEL_REQUESTED" {
		return 409, "此执行流已结束或正在取消", nil
	}
	n := run.nodes[node]
	if n == nil || n.kind != "APPROVAL" && n.kind != "SOURCE_REVIEW" {
		return 404, "审批节点不存在", nil
	}
	if n.status != "WAITING" || !n.started.Valid || run.join(n).State != "ready" || (run.host.Valid && !run.admitted.Valid) {
		return 409, "此节点没有等待审批", nil
	}
	now := r.now()
	if run.deadline() > 0 && now >= run.deadline() {
		if err = run.settle(ctx, tx, now); err != nil {
			return 0, "", err
		}
		if err = tx.Commit(); err != nil {
			return 0, "", err
		}
		return 409, "整链执行已超时，不能继续审批", nil
	}
	expires := deadline(run.route.nodes[node], n.started.Int64)
	waiting, err := n.waitingOutput()
	if err != nil {
		return 0, "", err
	}
	action := "execution-flow.approval.decision"
	if n.kind == "SOURCE_REVIEW" {
		action = "execution-flow.source-review.decision"
		if now < expires {
			_, hash, err := run.sourceReviewScope(node)
			if err != nil || waiting["scopeHash"] != hash || expected != hash {
				return 409, "源码审核范围已变化，请重新核对", nil
			}
		}
	}
	req := deliveryexec.GateRequest{RunID: id, NodeID: node, NodeType: n.kind, ConfigurationHash: run.configuration, Waiting: waiting, Now: now, ExpiresAt: expires, ActorID: actor, Decision: decision}
	if expected != "" {
		req.Expected = &expected
	}
	gate, err := deliveryexec.DecideGate(req)
	if err != nil {
		return 409, err.Error(), nil
	}
	if gate.Expired {
		if err = run.expire(ctx, tx, n, expires, now); err != nil {
			return 0, "", err
		}
	} else {
		if err = n.write(ctx, tx, gate.Status, gate.Summary, gate.Output, n.started, millis(now), nil); err != nil {
			return 0, "", err
		}
		details := object{"projectId": project, "nodeId": node, "decision": decision}
		if hash, ok := waiting["scopeHash"]; ok {
			details["scopeHash"] = hash
		}
		if err = run.audit(ctx, tx, now, actor, action, details); err != nil {
			return 0, "", err
		}
	}
	if err = run.settle(ctx, tx, now); err != nil {
		return 0, "", err
	}
	if err = tx.Commit(); err != nil {
		return 0, "", err
	}
	if run.dispatched && r.Wake != nil {
		r.Wake()
	}
	// A committed child decision stays final even if an older caller must be
	// resumed by Nest; the background cursor can retry transient parent errors.
	if run.parent.Valid && !run.active() {
		if err = r.Advance(ctx, run.parent.String); err != nil && !errors.Is(err, ErrUnsupported) {
			return 0, "", err
		}
	}
	if gate.Expired {
		return 409, "此节点的审批等待已超时", nil
	}
	return 200, "", nil
}
