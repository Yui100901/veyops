package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/Yui100901/veyops/internal/runledger"
)

type flowActionOrigin struct {
	Scene       *scenePin `json:"scene,omitempty"`
	Project     string    `json:"projectId"`
	Entry       string    `json:"entryId"`
	Version     int64     `json:"version"`
	Run         string    `json:"runId"`
	Node        string    `json:"nodeId"`
	Step        string    `json:"nodeRunId"`
	Iteration   int       `json:"iteration"`
	Deadline    int64     `json:"deadlineAt"`
	Grant       string    `json:"grantId"`
	Revision    int64     `json:"grantRevision"`
	Rule        string    `json:"ruleId,omitempty"`
	RuleVersion int64     `json:"ruleVersion,omitempty"`
}

func resourceFailure(task, msg string) graphadvance.ResourceResult {
	return graphadvance.ResourceResult{Task: task, Status: "FAILED", Message: msg}
}

// Called under the run row lock. A lost process before commit leaves neither
// the task nor the link. After commit only the observation path is reachable.
func (a *API) RunResource(ctx context.Context, tx *sql.Tx, r graphadvance.ResourceRequest) (graphadvance.ResourceResult, error) {
	q := a.recoveryRequest(ctx)
	q.tx = tx
	q.user.ID = r.Actor
	if r.Definition["type"] == "FLOW_CALL" {
		return q.runOperationStep(r)
	}
	if r.Definition["type"] != "RESOURCE_ACTION" {
		return q.observeResource(r)
	}
	if r.Task != "" {
		return q.observeFlowAction(r)
	}
	deny := resourceFailure("", "资源授权、目标、参数或绑定已变化，未派发。")
	if r.Cancel || r.Expired || r.Deadline <= now() || a.Vault == nil || a.NodeActionReady == nil || !a.NodeActionReady() {
		return resourceFailure("", "动作已到期或执行器不可用，未派发。"), nil
	}
	if e := q.graphLock(); e != nil {
		return deny, e
	}
	user, _, e := q.grantActor(r.Project, r.Actor)
	if e != nil {
		return deny, nil
	}
	q.user = user
	in := graphStart{project: r.Project, flowID: r.Entry, version: r.Version, triggerRule: field(r.Pin, "ruleId")}
	if r.Pin["source"] == "RULE" {
		if r.Trigger["id"] != in.triggerRule {
			return deny, nil
		}
		in.triggerType = "RULE"
		if nodeDecode(r.Pin["ruleVersion"], &in.ruleVersion) != nil {
			return deny, nil
		}
	}
	in.scene, e = q.restoreScene(r.Project, r.Pin)
	if e != nil {
		return deny, nil
	}
	p, e := q.flowAction(in, r.Definition, r.Inputs, false)
	if e != nil {
		var issue *problem
		if errors.As(e, &issue) {
			return deny, nil
		}
		return deny, e
	}
	if p.Permit == nil || p.Kind != "NODE_ACTION" || actionPin(p, r.Definition) != r.Pin["digest"] || p.Permit.Source != r.Pin["source"] {
		return deny, nil
	}
	origin := &flowActionOrigin{Project: r.Project, Entry: r.Entry, Version: r.Version, Run: r.Run, Node: r.Node, Step: r.Step, Iteration: 1, Deadline: r.Deadline,
		Grant: p.Permit.ID, Revision: p.Permit.Revision, Rule: p.Permit.Rule, RuleVersion: in.ruleVersion}
	if in.scene != nil {
		origin.Scene = &in.scene.pin
	}
	if !q.validActionRule(origin) {
		return deny, nil
	}
	p.Source.Flow = origin
	id, e := q.submitDeviceAction(p, "")
	if e != nil {
		return deny, e
	}
	var raw string
	if e = q.row("select payload_json from tasks where id=?", id).Scan(&raw); e != nil {
		return deny, e
	}
	if e = q.audit("node.action.flow", "task", id, object{"flow": origin, "count": len(p.Members), "capability": p.Intent.Capability.ID}); e != nil {
		return deny, e
	}
	return graphadvance.ResourceResult{Status: "WAITING", Task: id, Message: "已创建资源任务，等待逐台回执。", Output: object{"deadlineAt": r.Deadline, "payloadHash": tokenHash(raw), "total": len(p.Members)}}, nil
}

func (q *request) validActionRule(o *flowActionOrigin) bool {
	if o.Scene != nil {
		if _, e := q.resolveScene(o.Project, o.Scene.ID, o.Scene); e != nil {
			return false
		}
	}
	if o.Rule == "" {
		return o.RuleVersion == 0
	}
	if strings.HasPrefix(o.Rule, "op-") {
		return q.validOperationRule(o)
	}
	if strings.HasPrefix(o.Rule, "ev-") {
		return q.validEventStart(o)
	}
	rule, e := q.loadRule(o.Rule)
	return e == nil && rule.enabled && rule.project == o.Project && rule.flow == o.Entry && rule.version == o.Version && rule.actor == q.user.ID && rule.updated == o.RuleVersion
}

func (q *request) authorizeFlowTask(w nodeWork) error {
	f := w.action.Source.Flow
	g := q.grant
	if !q.api.Plan.Has("flows") || f == nil || f.Deadline <= now() || f.Iteration != 1 || g == nil || g.Project != f.Project || g.ID != f.Grant || g.Revision != f.Revision || g.Rule != f.Rule || q.grantSource != "FLOW" && q.grantSource != "RULE" || q.grantSource == "RULE" && g.Entry != f.Entry || !q.validActionRule(f) {
		return grantDenied()
	}
	if live, e := runledger.OperationLive(q.Context(), q.db(), f.Run); e != nil || !live {
		return grantDenied()
	}
	var output string
	var triggered bool
	e := q.row(`select n.output_json,r.trigger_type is not null from execution_node_runs n join execution_flow_runs r on n.run_id=r.id join tasks t on t.id=n.task_id
 where n.task_id=? and n.id=? and n.node_id=? and n.node_type='RESOURCE_ACTION' and n.status='WAITING'
 and r.id=? and r.project_id=? and r.flow_id=? and r.version=? and r.created_by=? and r.deleted_at is null and r.status in ('WAITING','RUNNING')
 and t.project_id=r.project_id and t.origin='FLOW' and t.idempotency_key='node-action:flow-'||n.id`, w.job.ID, f.Step, f.Node, f.Run, f.Project, f.Entry, f.Version, q.user.ID).Scan(&output, &triggered)
	var proof object
	if e != nil || triggered != (f.Rule != "") || json.Unmarshal([]byte(output), &proof) != nil || proof["payloadHash"] != tokenHash(string(w.job.Raw)) || proof["taskId"] != w.job.ID {
		return grantDenied()
	}
	return nil
}

func (q *request) observeFlowAction(r graphadvance.ResourceRequest) (graphadvance.ResourceResult, error) {
	result := graphadvance.ResourceResult{Task: r.Task, Status: "WAITING"}
	var raw, status string
	var completed sql.NullInt64
	e := q.row(`select payload_json,status,finished_at from tasks where id=? and task_type='NODE_ACTION' and origin='FLOW' and project_id=? and created_by=? and idempotency_key=? and deleted_at is null`, r.Task, r.Project, r.Actor, "node-action:flow-"+r.Step).Scan(&raw, &status, &completed)
	if errors.Is(e, sql.ErrNoRows) || e == nil && tokenHash(raw) != r.Previous["payloadHash"] {
		return graphadvance.ResourceResult{Task: r.Task, Status: "NEEDS_ATTENTION", Message: "子任务来源异常，停止并核实操作。"}, nil
	}
	if e != nil {
		return result, e
	}
	if !terminalTask(status) && (r.Cancel || r.Expired) {
		e = q.row(`update tasks set status=case when status='PENDING' then 'CANCELLED' else 'CANCEL_REQUESTED' end,
 cancel_requested_at=coalesce(cancel_requested_at,?),updated_at=?,finished_at=case when status='PENDING' then ? else finished_at end
 where id=? and status in ('PENDING','RUNNING') returning status`, r.At, r.At, r.At, r.Task).Scan(&status)
		if errors.Is(e, sql.ErrNoRows) {
			return result, nil
		}
		if e != nil {
			return result, e
		}
		if status == "CANCELLED" {
			if e = q.api.SettleNodeAction(q.Context(), q.tx, r.Task, true, false); e != nil {
				return result, e
			}
			if e = q.row("select status,finished_at from tasks where id=?", r.Task).Scan(&status, &completed); e != nil {
				return result, e
			}
		}
	}
	if !terminalTask(status) {
		return result, nil
	}
	targets, e := q.nodeTaskTargets(r.Task)
	if e != nil {
		return result, e
	}
	batches, e := q.nodeBatches(r.Task)
	if e != nil {
		return result, e
	}
	counts := map[string]int{}
	failed := []string{}
	operations := []object{}
	for _, t := range targets {
		st := field(t, "status")
		counts[st]++
		if st != "SUCCESS" {
			failed = append(failed, field(t, "nodeId"))
		}
		operations = append(operations, selectFields(t, "operationId", "nodeId", "nodeName", "status", "finishedAt"))
	}
	out := object{"taskId": r.Task, "total": len(targets), "success": counts["SUCCESS"], "failed": counts["FAILED"], "uncertain": counts["NEEDS_ATTENTION"], "cancelled": counts["CANCELLED"],
		"status": status, "allSucceeded": status == "SUCCESS", "failedTargets": failed, "operations": operations, "batches": batches}
	if len(targets) == 1 && status == "SUCCESS" {
		key := field(obj(r.Definition["resourceAction"]), "outputField")
		copyTypedResult(out, key, at(targets[0], "result", key))
	}
	result.Status, result.Output = status, out
	if r.Expired && status != "NEEDS_ATTENTION" && (!completed.Valid || completed.Int64 >= r.Deadline) {
		result.Status = "TIMED_OUT"
		out["stopReason"] = "TIMED_OUT"
	}
	result.Message = fmt.Sprintf("资源任务已结束，成功 %d，失败 %d，取消 %d，待核实 %d。", counts["SUCCESS"], counts["FAILED"], counts["CANCELLED"], counts["NEEDS_ATTENTION"])
	return result, nil
}
