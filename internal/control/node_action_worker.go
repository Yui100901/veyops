package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/Yui100901/veyops/internal/taskworker"
)

type nodeWork struct {
	job    *taskworker.Job
	action deviceAction
	args   object
	change taskworker.NodeChange
}
type nodeDispatch struct {
	command    device.Command
	send       func(context.Context, device.Command) (device.Delivery, error)
	connection gatewayConnection
	packet     []byte
	deadline   int64
}

func (a *API) RunNodeAction(ctx context.Context, j *taskworker.Job, change taskworker.NodeChange) error {
	work := nodeWork{job: j, change: change}
	var p struct {
		Action deviceAction `json:"nodeAction"`
	}
	if json.Unmarshal(j.Raw, &p) != nil || !p.Action.Policy.valid(false) || a.Vault == nil {
		return a.stopNodeTargets(ctx, work, "任务快照无效", true)
	}
	plaintext, err := a.Vault.OpenBound("node-task/"+j.ID, p.Action.ParametersSealed, gatewayPacketLimit)
	if err != nil || json.Unmarshal([]byte(plaintext), &work.args) != nil || work.args == nil {
		return a.stopNodeTargets(ctx, work, "动作参数不可用", true)
	}
	work.action = p.Action
	q := a.recoveryRequest(ctx)
	rows, err := q.rows("select operation_id,gateway_id,status from node_action_targets where task_id=? order by position", j.ID)
	if err != nil {
		return err
	}
	if len(rows) < 1 || len(rows) > 100 {
		return a.stopNodeTargets(ctx, work, "任务目标异常", true)
	}
	policy := work.action.Policy
	if policy.Strategy == "BATCHED" {
		return a.runDeviceBatches(ctx, work, len(rows))
	}
	stopOnFailure := policy.FailurePolicy == "STOP"
	pending := []object{}
	for _, r := range rows {
		if r["status"] == "PENDING" {
			pending = append(pending, r)
		} else if stopOnFailure && r["status"] != "SUCCESS" {
			return a.stopNodeTargets(ctx, work, "前序操作未成功", false)
		}
	}
	return a.runNodeWindow(ctx, work, pending)
}

// Each window drains already admitted sends even when no more work may start.
func (a *API) runNodeWindow(ctx context.Context, work nodeWork, pending []object) error {
	policy := work.action.Policy
	batched := policy.Strategy == "BATCHED"
	stopOnFailure := policy.FailurePolicy == "STOP"
	q := a.recoveryRequest(ctx)
	// A slot stays occupied until a final receipt (or timeout). The network
	// connection slot is released as soon as the HTTPS exchange finishes.
	type outcome struct {
		ok        bool
		err       error
		operation string
	}
	done := make(chan outcome, policy.MaxParallel)
	ctx, cancel := context.WithCancel(ctx)
	running := 0
	defer func() {
		cancel()
		for running > 0 {
			<-done
			running--
		}
	}()
	for len(pending) > 0 || running > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		for running < policy.MaxParallel && len(pending) > 0 {
			target := pending[0]
			pending = pending[1:]
			running++
			go func() {
				ok, e := a.runDeviceTarget(ctx, work, field(target, "operation_id"), field(target, "gateway_id"))
				done <- outcome{ok, e, field(target, "operation_id")}
			}()
		}
		result := <-done
		running--
		if result.err != nil {
			return result.err
		}
		if !result.ok && batched {
			// Unknown delivery stops further admissions, including the rest of this window.
			var status string
			if e := q.row("select status from node_action_targets where operation_id=?", result.operation).Scan(&status); e != nil {
				return e
			}
			if stopOnFailure || status != "FAILED" {
				pending = nil
			}
		} else if !result.ok && stopOnFailure {
			return a.stopNodeTargets(ctx, work, "前序操作未成功", false)
		}
	}
	return nil
}

func (a *API) stopNodeTargets(ctx context.Context, w nodeWork, message string, invalid bool) error {
	return w.change(ctx, func(tx *sql.Tx) error {
		q := a.recoveryRequest(ctx)
		q.tx = tx
		state := "CANCELLED"
		if invalid {
			state = "FAILED"
		}
		_, e := q.exec("update node_action_targets set status=?,finished_at=?,error_summary=? where task_id=? and status='PENDING'", state, now(), message, w.job.ID)
		return e
	})
}

func (a *API) runDeviceTarget(ctx context.Context, w nodeWork, operation, gateway string) (bool, error) {
	release, err := a.Connections.Acquire(ctx, "node-gateway/"+gateway, false)
	if err != nil {
		return false, err
	}
	defer release()
	var dispatch nodeDispatch
	releaseAdmission := a.Plan.Admit()
	err = w.change(ctx, func(tx *sql.Tx) error {
		q := a.recoveryRequest(ctx)
		q.tx = tx
		if w.action.Policy.Strategy == "BATCHED" {
			// The lease lock serializes new dispatches with already recorded
			// failures. Do not start a queued goroutine after a stop decision.
			var blocked int
			if e := q.row(`select count(*) from node_action_targets t
 join node_action_batches b on b.task_id=t.task_id and t.position>=b.first_position and t.position<b.first_position+b.planned
 where b.task_id=? and b.status='RUNNING' and (t.status in ('NEEDS_ATTENTION','CANCELLED') or (t.status='FAILED' and ?=1))`,
				w.job.ID, nodeBit(w.action.Policy.FailurePolicy == "STOP")).Scan(&blocked); e != nil {
				return e
			}
			if blocked > 0 {
				return nil
			}
		}
		d, e := q.prepareNodeDispatch(w, operation)
		if e != nil {
			var p *problem
			if !errors.As(e, &p) {
				return e
			}
			reason := "派发前复核未通过，未发送"
			if p.status == 429 {
				reason = "网关请求频率已达上限，未发送"
			}
			if _, e = q.exec(`update node_action_targets set status='FAILED',finished_at=?,error_summary=? where task_id=? and operation_id=? and status='PENDING'`, now(), reason, w.job.ID, operation); e != nil {
				return e
			}
			q.user = User{}
			return q.audit("node.action.blocked", "task", w.job.ID, object{"operationId": operation, "status": p.status})
		}
		dispatch = d
		return nil
	})
	releaseAdmission()
	if err != nil || dispatch.packet == nil {
		return false, err
	}
	// The durable DISPATCHING transition is the point of no automatic retry.
	// A transport error cannot prove whether the device took effect.
	sendCtx, stop := context.WithDeadline(ctx, time.UnixMilli(dispatch.deadline))
	var delivery device.Delivery
	var networkErr error
	if dispatch.send == nil {
		delivery.Reply, networkErr = a.gateway.exchange(sendCtx, dispatch.connection, dispatch.packet)
	} else {
		delivery, networkErr = dispatch.send(sendCtx, dispatch.command)
	}

	stop()
	release()
	err = w.change(ctx, func(tx *sql.Tx) error {
		q := a.recoveryRequest(ctx)
		q.tx = tx
		if errors.Is(networkErr, device.ErrNotSent) {
			_, e := q.exec(`update node_action_targets set status='FAILED',sent_at=null,deadline_at=null,finished_at=?,error_summary=?
 where operation_id=? and status='DISPATCHING'`, now(), "连接不可用，未发送", operation)
			return e
		}
		if networkErr != nil {
			return q.markNodeUnknown(operation, "未能确认线路送达，需核实实际状态")
		}
		if dispatch.send != nil {
			if delivery.Acknowledged {
				_, e := q.exec("update node_operation_routes set transport_acked_at=? where operation_id=?", now(), operation)
				return e
			}
			return nil
		}
		return q.synchronousReceipt(operation, w.action.Capability, delivery.Reply, dispatch.connection.key)
	})
	if err != nil {
		return false, err
	}
	q := a.recoveryRequest(ctx)
	// Native WSS and MQTT sessions shut down with the listener. Once the
	// host is closing, waiting out the lease drain cannot produce a reply.
	// Return control to the lease owner for durable interruption settlement.
	var transportClosing <-chan struct{}
	if dispatch.send != nil {
		transportClosing = a.ServiceClosing
	}
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		var status string
		if e := q.row("select status from node_action_targets where operation_id=?", operation).Scan(&status); e != nil {
			return false, e
		}
		if status != "ACCEPTED" && status != "DISPATCHING" {
			return status == "SUCCESS", nil
		}
		if now() >= dispatch.deadline {
			if e := w.change(ctx, func(tx *sql.Tx) error {
				inner := a.recoveryRequest(ctx)
				inner.tx = tx
				return inner.markNodeUnknown(operation, "等待设备回执超时")
			}); e != nil {
				return false, e
			}
			continue
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-transportClosing:
			return false, context.Canceled
		case <-ticker.C:
		}
	}
}

func (q *request) prepareNodeDispatch(w nodeWork, operation string) (nodeDispatch, error) {
	var d nodeDispatch
	if !q.api.Plan.Has("actions") {
		return d, reject(409, "节点控制已停用")
	}
	ref := w.action.Capability
	if err := q.authorizeNodeDispatch(w); err != nil {
		return d, err
	}
	rows, err := q.rows(`select d.node_id,d.external_id,d.gateway_id,d.binding_stamp,d.receipt_revision,g.origin,g.address,g.credential_id,
 o.operation,o.parameters_json,f.protocol,f.dispatch_json,f.receipt_json from node_action_targets d
 join node_operation_routes f on f.operation_id=d.operation_id
 left join node_gateways g on g.id=d.gateway_id and f.protocol='GATEWAY'
 left join node_gateway_operations o on o.gateway_id=g.id and o.capability_id=d.capability_id and o.capability_version=d.capability_version
 where d.task_id=? and d.operation_id=? and d.status='PENDING' and d.capability_id=? and d.capability_version=?`, w.job.ID, operation, ref.ID, ref.Version)
	if err != nil {
		return d, err
	}
	if len(rows) != 1 {
		return d, reject(409, "原线路映射已变化")
	}
	r := rows[0]
	id := field(r, "node_id")
	if g := q.grant; g != nil && (!slices.Contains(g.Targets, id) || !g.allowsParameters(w.args)) {
		return d, grantDenied()
	}
	bindings, err := q.effectiveNodeBindings([]string{id})
	if err != nil {
		return d, err
	}
	b, ok := findNodeBinding(bindings[id], ref.ID, ref.Version)
	if !ok || b.Builtin || b.Protocol != r["protocol"] || !b.Ready || !b.CanControl {
		return d, reject(403, "设备动作已不可用")
	}
	identities, err := q.actionIdentities([]string{id}, ref)
	if err != nil {
		return d, err
	}
	identity := identities[0]
	if identity.Stamp != r["binding_stamp"] || identity.External != r["external_id"] || identity.Gateway != r["gateway_id"] || identity.ReceiptRevision != r["receipt_revision"] {
		return d, reject(409, "设备身份已变化")
	}
	at := now()
	d.deadline = at + int64(w.action.Policy.ReceiptTimeout)*1000
	if f := w.action.Source.Flow; f != nil {
		if f.Deadline <= at {
			return d, grantDenied()
		}
		d.deadline = min(d.deadline, f.Deadline)
	}
	if err = q.buildDevicePacket(&d, w, operation, id, b, r, identity); err != nil {
		return d, err
	}
	res, err := q.exec("update node_action_targets set status='DISPATCHING',sent_at=?,deadline_at=? where operation_id=? and status='PENDING'", at, d.deadline, operation)
	if err != nil {
		return d, err
	}
	if n, e := res.RowsAffected(); e != nil {
		return d, e
	} else if n != 1 {
		return d, taskworker.ErrLease
	}
	return d, q.audit("node.action.dispatch", "task", w.job.ID, object{"operationId": operation, "nodeId": id, "capability": ref.ID})
}

func (q *request) authorizeNodeDispatch(w nodeWork) error {
	// The task row and lease are held by the worker. Read the current actor
	// before taking the graph lock, and never expand the frozen target list.
	auth := `select u.id,u.role,t.origin from users u join tasks t on t.created_by=u.id
 where t.id=? and t.task_type='NODE_ACTION' and t.status='RUNNING' and t.deleted_at is null and t.payload_json=?
 and u.status='ACTIVE' and u.must_change_password=0 and u.role in ('ADMIN','OPERATOR')
`
	if q.api.Database.Dialect == "postgres" {
		auth += " for share of u nowait"
	}
	var origin string
	err := q.row(auth, w.job.ID, string(w.job.Raw)).Scan(&q.user.ID, &q.user.Role, &origin)
	if errors.Is(err, sql.ErrNoRows) {
		return reject(403, "执行授权已撤回")
	}
	if err != nil {
		return err
	}
	if err = q.graphLock(); err != nil {
		return err
	}
	scope, e := q.resourceScopeFor(q.user.ID)
	if e != nil {
		return e
	}
	q.user.Restricted = scope.Restricted
	if err = q.restorePermit(w.action.Permit); err != nil {
		return err
	}
	if origin == "FLOW" {
		if err = q.authorizeFlowTask(w); err != nil {
			return err
		}
	} else if origin != "USER" || w.action.Source.Flow != nil || q.grant != nil && q.grantSource != "MANUAL" {
		return grantDenied()
	}
	if err = q.checkTaskGrant(w.job.ID); err != nil {
		return err
	}

	return nil
}
