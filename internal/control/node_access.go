package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// Device permissions are explicit contract metadata. They never turn a
// gateway into an SSH executor or grant command access to a scoped account.
func (q *request) canControlNode(b nodeBinding) bool {
	if !q.api.Plan.Has("actions") || b.Builtin && !q.api.Plan.Has("operations") || !b.Builtin && !q.api.Plan.Allows("task", "NODE_ACTION") {
		return false
	}
	if q.user.Restricted && q.grant == nil || q.user.MustChange || !b.Enabled || b.State != "PUBLISHED" || b.Direction != "ACTION" {
		return false
	}
	if g := q.grant; g != nil {
		if b.Builtin || g.Subject != q.user.ID || g.Capability != (nodeCapabilityRef{b.ID, b.Version}) || g.Purpose != "CONTROL" && g.Purpose != "AUTOMATE" || g.Purpose == "AUTOMATE" && !b.Policy.Automation {
			return false
		}
	}
	if b.Builtin {
		p, ok := q.api.protocol("SSH")
		if !ok || !p.Allows("DISPATCH") || b.ID != "server.exec" || b.Version != 1 || b.Adapter != "SSH" {
			return false
		}
	} else if !validNodeKey(b.ID) || b.Policy.Approval == "INDEPENDENT" && (q.grant == nil || q.grant.Approver == "") {
		return false
	}
	return q.user.Role == "ADMIN" || q.user.Role == "OPERATOR" && b.Permission == "OPERATOR"
}

func (q *request) checkCommandCapabilities(targets []sshTarget) error {
	ids := make([]string, 0, len(targets))
	for _, target := range targets {
		ids = append(ids, target.ID)
	}
	var count int
	if err := q.row(`select count(*) from nodes n join node_bindings b on b.node_id=n.id
        join node_capabilities c on c.id=b.capability_id and c.version=b.capability_version
        where n.server_id=n.id and n.type_id='server' and n.state='ACTIVE' and b.capability_id='server.exec' and b.capability_version=1
        and b.enabled=1 and c.state='PUBLISHED' and c.builtin=1 and c.adapter='SSH' and n.id in (`+q.listParam()+")", encode(ids)).Scan(&count); err != nil {
		return err
	}
	if count != len(distinct(ids)) {
		return reject(403, "目标未开放命令执行，已拒绝整批操作")
	}
	return nil
}

// CheckNodeCommand runs inside the existing task lease transaction before
// admission, step creation and the final remote guard. Re-evaluate the actor
// and the frozen targets. Never resolve a mutable group into this task again.
func (a *API) CheckNodeCommand(ctx context.Context, tx *sql.Tx, task string, raw []byte) error {
	q := a.recoveryRequest(ctx)
	q.tx = tx
	var kind string
	query := `select u.id,u.role,t.task_type from tasks t join users u on t.created_by=u.id
        where t.id=? and t.status='RUNNING' and t.deleted_at is null and u.status='ACTIVE'
        and u.role in ('ADMIN','OPERATOR') and u.must_change_password=0 and t.payload_json=?`
	if a.Database.Dialect == "postgres" {
		query += " for share of u"
	}
	if err := q.row(query, task, string(raw)).Scan(&q.user.ID, &q.user.Role, &kind); err != nil {
		return err
	}
	var plan struct {
		Targets        []sshTarget       `json:"targets"`
		AccessRevision string            `json:"accessRevision"`
		NodeSource     *nodeActionSource `json:"nodeSource"`
	}
	if json.Unmarshal(raw, &plan) != nil || len(plan.Targets) == 0 || len(plan.Targets) > 100 {
		return reject(409, "任务目标异常")
	}
	if plan.NodeSource != nil && !a.Plan.Has("actions") {
		return reject(409, "节点控制模块已停用")
	}
	scope, e := q.resourceScopeFor(q.user.ID)
	if e != nil {
		return e
	}
	if scope.Restricted || plan.AccessRevision != "" {
		if !scope.Restricted || scope.Revision != plan.AccessRevision || kind != "COMMAND" {
			return reject(403, "命令授权已变化")
		}
		explicit := selectedHosts{}
		for _, target := range plan.Targets {
			explicit.ServerIDs = append(explicit.ServerIDs, target.ID)
		}
		if err := q.authorizeCommandSelection(explicit); err != nil {
			return err
		}
	}
	if e = q.checkOperationTargets(plan.Targets); e != nil {
		return e
	}
	ids := make([]string, 0, len(plan.Targets))
	for _, t := range plan.Targets {
		ids = append(ids, t.ID)
	}
	actual, e := q.sshTargets(ids)
	if e != nil {
		return e
	}
	for i, t := range actual {
		frozen := plan.Targets[i]
		if t.Host != frozen.Host || t.Port != frozen.Port || t.Username != frozen.Username || t.CredentialID != frozen.CredentialID || t.Fingerprint != frozen.Fingerprint || t.Nonce != frozen.Nonce {
			return reject(409, "已确认的 SSH 身份发生变化")
		}
	}
	return nil
}

// Record authenticated denials after rolling back the rejected write. Do
// not copy a submitted resource, parameters, token or a resolved member list.
func (q *request) auditNodeDenial(method, path string, status int) {
	if (status != 403 && !(status == 401 && strings.HasPrefix(path, "node-actions/"))) || len(q.token) != 64 || (!strings.HasPrefix(path, "node") && path != "commands/execute" && path != "commands/preview") {
		return
	}
	if q.user.ID == "" {
		if err := q.row("select user_id from auth_sessions where token_hash=? and revoked_at is null and expires_at>?", tokenHash(q.token), now()).Scan(&q.user.ID); err != nil {
			return
		}
	}
	_ = q.audit("node.access.denied", "node", nil, object{"method": method, "route": path})
}
