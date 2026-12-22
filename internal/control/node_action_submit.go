package control

import (
	"context"
	"encoding/json"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const nodePreviewTTL = int64(5 * time.Minute / time.Millisecond)
const nodePlanLimit = 512 << 10

type deviceAction struct {
	Permit           *permitProof      `json:"permit,omitempty"`
	Source           nodeActionSource  `json:"source"`
	Capability       nodeCapabilityRef `json:"capability"`
	Name             string            `json:"name"`
	Policy           nodeActionPolicy  `json:"policy"`
	ParametersSealed string            `json:"parametersSealed"`
}

func (a *API) nodeActionRoutes(r chi.Router) {
	a.route(r, "POST", "node-actions/preview", 200, operator, previewNodeAction)
	a.route(r, "POST", "node-actions/retry-preview", 200, operator, previewNodeRetry)
	a.route(r, "POST", "node-actions/confirmation", 200, operator, lookupNodeConfirmation)
	a.route(r, "POST", "node-actions/execute", 201, operator, executeNodeAction)
}

func previewNodeAction(q *request) (any, error) {
	o, err := q.nodeBody("target", "capability", "parameters", "policy")
	if err != nil {
		return nil, err
	}
	intent, err := parseActionIntent(o)
	if err != nil {
		return nil, err
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	return q.storeNodePreview(intent)
}

func (q *request) storeNodePreview(intent nodeActionIntent) (any, error) {
	p, err := q.planNodeAction(intent)
	if err != nil {
		return nil, err
	}
	if q.api.Vault == nil {
		return nil, reject(503, "执行凭据服务未就绪")
	}
	id := uuid.NewString()
	raw := encode(p)
	if len(raw) > nodePlanLimit {
		return nil, reject(413, "预览数据过大")
	}
	sealed, err := q.api.Vault.SealBound("node-preview/"+q.user.ID+"/"+id, raw)
	if err != nil {
		return nil, err
	}
	at := now()
	var grantID any
	if q.grant != nil {
		grantID = q.grant.ID
	}
	_, err = q.exec(`insert into node_action_previews(id,actor_id,intent_sealed,stamp,created_at,expires_at,grant_id) values(?,?,?,?,?,?,?)`, id, q.user.ID, sealed, tokenHash(raw), at, at+nodePreviewTTL, grantID)
	if err != nil {
		return nil, err
	}
	out := p.summary()
	out["parameters"] = p.Intent.Parameters
	out["previewId"], out["expiresAt"] = id, at+nodePreviewTTL
	return out, q.audit("node.action.preview", "node-action", id, object{"capability": p.Intent.Capability.ID, "targetCount": len(p.Members)})
}

func executeNodeAction(q *request) (any, error)      { return confirmNodeAction(q, true) }
func lookupNodeConfirmation(q *request) (any, error) { return confirmNodeAction(q, false) }

func confirmNodeAction(q *request, submit bool) (any, error) {
	o, err := q.nodeBody("previewId", "confirmationId")
	if err != nil {
		return nil, err
	}
	id, confirmation := field(o, "previewId"), field(o, "confirmationId")
	if _, err = uuid.Parse(id); err != nil || !confirmationKey.MatchString(confirmation) {
		return nil, reject(400, "预览或确认编号格式无效")
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	// Authenticated role and scope were re-read under the actor lock. Resolve
	// retries before expiry, and never reuse a deleted or inaccessible task.
	rows, err := q.rows(`select p.id,p.grant_id,p.confirmation_id,p.task_id,p.intent_sealed,p.stamp,p.created_at,p.expires_at,t.task_type
 from node_action_previews p left join tasks t on t.id=p.task_id and t.created_by=p.actor_id and t.deleted_at is null
 where p.actor_id=? and (p.id=? or p.confirmation_id=?)`, q.user.ID, id, confirmation)
	if err != nil {
		return nil, err
	}
	conflict := actionConflict("CONFIRMATION_CONFLICT", "确认编号或预览已另作他用，请重新预览", nil)
	if len(rows) == 0 {
		return nil, actionConflict("PREVIEW_EXPIRED", "预览不存在或已过期，请重新预览", nil)
	}
	if len(rows) != 1 || rows[0]["id"] != id {
		return nil, conflict
	}
	row := rows[0]
	if q.grant == nil && row["grant_id"] != nil || q.grant != nil && row["grant_id"] != q.grant.ID {
		return nil, grantDenied()
	}
	if row["task_id"] != nil {
		if row["confirmation_id"] != confirmation || row["task_type"] == nil {
			return nil, conflict
		}
		return object{"taskId": row["task_id"], "taskType": row["task_type"]}, nil
	}
	if row["expires_at"].(int64) <= now() {
		return nil, actionConflict("PREVIEW_EXPIRED", "预览已过期，请重新预览", nil)
	}
	if !submit {
		return object{"taskId": nil}, nil
	}
	if q.api.Vault == nil {
		return nil, reject(503, "执行凭据服务未就绪")
	}
	raw, err := q.api.Vault.OpenBound("node-preview/"+q.user.ID+"/"+id, field(row, "intent_sealed"), nodePlanLimit)
	var before nodeActionPlan
	if err != nil || tokenHash(raw) != row["stamp"] || json.Unmarshal([]byte(raw), &before) != nil || before.Actor != q.user.ID {
		return nil, actionConflict("PREVIEW_STALE", "预览已失效，请重新预览", nil)
	}
	if err = q.checkPreviewModules(before, row["created_at"].(int64)); err != nil {
		return nil, err
	}
	current, err := q.planNodeAction(before.Intent)
	if err != nil || tokenHash(encode(current)) != row["stamp"] {
		return nil, before.stale(err, current)
	}
	if row["expires_at"].(int64) <= now() {
		return nil, actionConflict("PREVIEW_EXPIRED", "预览已过期，请重新预览", nil)
	}
	var task string
	if current.Kind == "COMMAND" {
		task, err = q.submitNodeCommand(current, id)
	} else {
		if q.api.NodeActionReady == nil || !q.api.NodeActionReady() {
			return nil, reject(503, "设备动作执行器未就绪，未创建任务")
		}
		task, err = q.submitDeviceAction(current, id)
	}
	if err != nil {
		return nil, err
	}
	// The unique (actor, confirmation) and single preview row are also DB
	// backstops. The entire submission rolls back if any target write fails.
	_, err = q.exec("update node_action_previews set task_id=?,confirmation_id=?,intent_sealed='' where id=?", task, confirmation, id)
	if err != nil {
		return nil, err
	}
	if err = q.audit("node.action.execute", "task", task, object{"previewId": id, "capability": current.Intent.Capability.ID, "targetCount": len(current.Members), "sourceKind": current.Source.Kind}); err != nil {
		return nil, err
	}
	return object{"taskId": task, "taskType": current.Kind}, nil
}

func (q *request) submitNodeCommand(p nodeActionPlan, previewID string) (string, error) {
	ids := make([]any, len(p.Members))
	for i, m := range p.Members {
		ids[i] = m.ID
	}
	policy := p.Intent.Policy
	v, err := q.submitCommandWithSource(object{"serverIds": ids, "command": p.Intent.Parameters["command"], "confirmed": true,
		"timeout": p.Intent.Parameters["timeoutSeconds"], "strategy": policy.Strategy, "maxParallel": float64(policy.MaxParallel), "failurePolicy": policy.FailurePolicy,
		"expectedTargetHash": p.SSHHash, "confirmationId": tokenHash("node-command/" + previewID), "name": nodeActionName(p)}, &p.Source, &policy)
	if err != nil {
		return "", err
	}
	return field(obj(v), "id"), nil
}
func nodeActionName(p nodeActionPlan) string {
	n := []rune(p.Source.Name + " · " + p.Name)
	return string(n[:min(len(n), 120)])
}

func (q *request) submitDeviceAction(p nodeActionPlan, previewID string) (string, error) {
	id, at := uuid.NewString(), now()
	sealed, err := q.api.Vault.SealBound("node-task/"+id, encode(p.Intent.Parameters))
	if err != nil {
		return "", err
	}
	action := deviceAction{p.Permit, p.Source, p.Intent.Capability, p.Name, p.Intent.Policy, sealed}
	payload := object{"nodeAction": action}
	if p.Intent.RetryOf != "" {
		payload["sourceTaskId"] = p.Intent.RetryOf
	}
	origin, key := "USER", "node-action:"+previewID
	var project any
	if f := p.Source.Flow; f != nil {
		if p.Permit == nil || p.Permit.Source != "FLOW" && p.Permit.Source != "RULE" || p.Intent.RetryOf != "" || f.Step == "" || f.Project != p.Permit.Project {
			return "", grantDenied()
		}
		origin, project, key = "FLOW", f.Project, "node-action:flow-"+f.Step
	}
	_, err = q.exec(`insert into tasks(id,task_type,name,created_by,idempotency_key,payload_json,created_at,updated_at,available_at,origin,project_id)
 values(?,'NODE_ACTION',?,?,?,?,?,?,?,?,?)`, id, nodeActionName(p), q.user.ID, key, encode(payload), at, at, at, origin, project)
	if err != nil {
		return "", err
	}
	if g := p.Permit; g != nil {
		if _, err = q.exec(`insert into project_grant_usage(task_id,grant_id,grant_revision,source,entry_id,rule_id,subject_id,publisher_id,created_at)values(?,?,?,?,?,?,?,?,?)`, id, g.ID, g.Revision, g.Source, g.Entry, g.Rule, g.Subject, g.Publisher, at); err != nil {
			return "", err
		}
	}
	if e := q.createBatches(id, p.Intent.Policy.batches(len(p.Members))); e != nil {
		return "", e
	}
	for i, m := range p.Members {
		a := p.Identities[i]
		operation := uuid.NewString()
		// Submit under the graph lock, serializing equal-clock submissions in
		// device order without touching task_targets or server queue timestamps.
		result, err := q.exec(`insert into node_action_targets(operation_id,task_id,position,node_id,node_name,type_id,type_version,
   capability_id,capability_version,gateway_id,external_id,credential_id,binding_stamp,receipt_revision,queued_at)
   select ?,?,?,n.id,n.name,n.type_id,n.type_version,?,?,?,?,?,?,?,
   (select case when max(queued_at)>=? then max(queued_at)+1 else ? end from node_action_targets where node_id=n.id)
   from nodes n where n.id=?`, operation, id, i, p.Intent.Capability.ID, p.Intent.Capability.Version, a.Gateway, a.External, a.Credential, a.Stamp, a.ReceiptRevision, at, at, m.ID)
		if err != nil {
			return "", err
		}
		if n, e := result.RowsAffected(); e != nil {
			return "", e
		} else if n != 1 {
			return "", actionConflict("PREVIEW_STALE", "目标已变化，未创建任务", nil)
		}
		if err = q.expectProperties(m.ID, operation, p); err != nil {
			return "", err
		}
		if err = q.freezeOperation(operation, a, p); err != nil {
			return "", err
		}
	}
	if p.Intent.RetryOf != "" {
		if err = q.linkNodeRetry(p.Intent, id); err != nil {
			return "", err
		}
	}
	q.enqueuedTask = true
	return id, nil
}

func (a *API) NodePreviewSweep(owner failureOwner) func(context.Context, int64) error {
	return func(ctx context.Context, at int64) error {
		q := a.recoveryRequest(ctx)
		_, err := q.jobTransaction(func() (any, error) {
			if e := owner(ctx, q.tx); e != nil {
				return nil, e
			}
			if e := q.graphLock(); e != nil {
				return nil, e
			}
			return q.exec("delete from node_action_previews where task_id is null and expires_at<=?", at)
		})
		return err
	}
}
