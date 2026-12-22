package graphadvance

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

func (run *execution) confirmationKey(n *nodeRun, start int64) string {
	data, _ := json.Marshal([]any{run.id, run.version, run.configuration, n.key, start, run.route.nodes[n.key]["confirmation"]})
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func (run *execution) waitConfirmation(ctx context.Context, tx *sql.Tx, n *nodeRun, def object, now int64) error {
	c := obj(def["confirmation"])
	if n.status != "WAITING" {
		expires := now + seconds(c["timeoutSeconds"], 604800)*1000
		return n.write(ctx, tx, "WAITING", "等待人工确认。", object{"scopeHash": run.confirmationKey(n, now), "expiresAt": expires}, millis(now), sql.NullInt64{}, nil)
	}
	if now < n.started.Int64+seconds(c["timeoutSeconds"], 604800)*1000 {
		return nil
	}
	return run.completeConfirmation(ctx, tx, n, now, "", "TIMEOUT", "确认已超时。")
}
func (run *execution) completeConfirmation(ctx context.Context, tx *sql.Tx, n *nodeRun, now int64, actor, decision, reason string) error {
	out, err := n.waitingOutput()
	if err != nil {
		return err
	}
	if out["scopeHash"] != run.confirmationKey(n, n.started.Int64) {
		return ErrUnsupported
	}
	match := "CASE:" + decision
	if err = run.route.choose(n.key, match); err != nil {
		return err
	}
	out["branchId"], out["decision"], out["decidedAt"], out["reason"] = match, decision, now, reason
	if actor != "" {
		out["actorId"] = actor
	}
	if err = n.write(ctx, tx, "SUCCESS", "人工确认已结束。", out, n.started, millis(now), nil); err != nil {
		return err
	}
	return run.audit(ctx, tx, now, actor, "execution-flow.confirmation", object{"projectId": run.project, "nodeId": n.key, "decision": decision, "reason": reason, "scopeHash": out["scopeHash"]})
}

// Confirm has a separate endpoint, scope hash and audit action from release
// approval. Its only effect is to choose a control-flow outlet.
func (r *Runner) Confirm(ctx context.Context, actor, project, id, node, decision, expected, reason string) (int, string, error) {
	reason = strings.TrimSpace(reason)
	if actor == "" || !slices.Contains([]string{"CONFIRM", "REJECT", "CANCEL"}, decision) || reason == "" || utf8.RuneCountInString(reason) > 500 || flowsteps.Sensitive(reason) || flowsteps.HasPathControl(reason) {
		return 400, "请填写 1 到 500 字的普通确认依据", nil
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback()
	var role string
	query := "select role from users where id=$1 and status='ACTIVE' and must_change_password=0 and not exists(select 1 from system_settings where key='access:user:'||$1)"
	if r.db.Dialect == "postgres" {
		query += " for share"
	}
	if err = tx.QueryRowContext(ctx, query, actor).Scan(&role); errors.Is(err, sql.ErrNoRows) {
		return 403, "确认权限已失效", nil
	} else if err != nil {
		return 0, "", err
	}
	run, err := r.load(ctx, tx, id, project)
	if errors.Is(err, sql.ErrNoRows) {
		return 404, "执行记录不存在", nil
	}
	if errors.Is(err, ErrUnsupported) {
		return 409, "此执行链需要恢复对应的步骤提供方", nil
	}
	if err != nil {
		return 0, "", err
	}
	if !run.active() || run.status == "CANCEL_REQUESTED" {
		return 409, "此执行链已结束或正在取消", nil
	}
	n := run.nodes[node]
	if n == nil || n.kind != "CONFIRM" {
		return 404, "人工确认步骤不存在", nil
	}
	c := obj(run.route.nodes[node]["confirmation"])
	if !flowsteps.CanConfirm(c, run.owner, actor, role) {
		return 403, "当前账号不在确认范围内", nil
	}
	if n.status != "WAITING" || !n.started.Valid || run.join(n).State != "ready" || expected != run.confirmationKey(n, n.started.Int64) {
		return 409, "确认事项已变化或已处理", nil
	}
	now := r.now()
	expired := now >= n.started.Int64+seconds(c["timeoutSeconds"], 604800)*1000 || run.deadline() > 0 && now >= run.deadline()
	if !expired {
		if err = run.completeConfirmation(ctx, tx, n, now, actor, decision, reason); err != nil {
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
	if expired {
		return 409, "确认期限已过", nil
	}
	return 201, "", nil
}
