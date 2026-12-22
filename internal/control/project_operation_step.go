package control

import (
	"errors"
	"maps"
	"strings"

	"github.com/Yui100901/veyops/internal/flowsteps"
	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/google/uuid"
)

func (q *request) runOperationStep(r graphadvance.ResourceRequest) (graphadvance.ResourceResult, error) {
	if r.Child != "" {
		return q.observeOperationChild(r)
	}
	if id := field(r.Previous, "approvalId"); id != "" {
		return q.observeOperationApproval(r, id)
	}
	if r.Cancel || r.Expired || r.Deadline <= now() {
		return graphadvance.ResourceResult{Status: "TIMED_OUT", Message: "操作已到期，未创建子运行。"}, nil
	}
	if e := q.graphLock(); e != nil {
		return graphadvance.ResourceResult{}, e
	}
	if _, e := q.exec("savepoint project_call"); e != nil {
		return graphadvance.ResourceResult{}, e
	}
	result, e := q.startOperationChild(r)
	if e != nil {
		var issue *problem
		if !errors.As(transactionalCallError(e), &issue) || issue.status >= 500 {
			return result, e
		}
		if _, e = q.exec("rollback to savepoint project_call"); e != nil {
			return result, e
		}
		result = resourceFailure("", issue.message)
	}
	_, e = q.exec("release savepoint project_call")
	return result, e
}

func (q *request) startOperationChild(r graphadvance.ResourceRequest) (graphadvance.ResourceResult, error) {
	var result graphadvance.ResourceResult
	user, _, e := q.grantActor(r.Project, r.Actor)
	if e != nil {
		return result, e
	}
	q.user = user
	if e = q.row("select username from users where id=?", r.Actor).Scan(&q.user.Username); e != nil {
		return result, e
	}
	parent := graphStart{project: r.Project, flowID: r.Entry, version: r.Version}
	pin, in, e := q.planOperationCall(parent, r.Definition, false)
	if e != nil {
		return result, e
	}
	if pin["digest"] != r.Pin["digest"] {
		return result, reject(409, "项目操作、调用人、目标或权限已变化，未创建子运行")
	}
	op, e := q.operationByID(in.operation.ID)
	if e != nil {
		return result, e
	}
	cfg := obj(r.Definition["operationCall"])
	args := maps.Clone(obj(cfg["parameters"]))
	maps.Copy(args, r.Inputs)
	in.inputs, e = op.arguments(args, field(cfg, "sceneId"), nil)
	if e != nil {
		return result, e
	}
	in.operation.Parent, in.operation.Step, in.operation.Deadline = r.Run, r.Step, r.Deadline
	in.key = "call-" + r.Step
	in.callCount = nil
	in.probingCall = false
	p, preview, e := q.operationPlan(in, true)
	if e != nil {
		return result, e
	}
	in.expected = field(preview, "configurationHash")
	in.hash = selectionHash([]any{"FLOW_CALL", r.Step, r.Pin["digest"], in.inputs, in.expected})
	output := object{"operationId": op.ID, "operationName": op.Name, "callId": r.Step, "revision": op.Revision, "projectId": op.Project, "parameters": args, "sceneId": in.inputs["sceneId"], "deadlineAt": r.Deadline}
	if preview["protected"] == true {
		v, e := q.operationRelease(in, "项目操作 "+op.Name+"，父运行 "+r.Run)
		if e != nil {
			return result, e
		}
		output["approvalId"] = obj(v)["id"]
		return graphadvance.ResourceResult{Status: "WAITING", Message: "等待独立审批及申请人执行，尚未创建子运行。", Output: output}, nil
	}
	id := uuid.NewString()
	if e = q.insertOperation(in, p, preview, id); e != nil {
		return result, e
	}
	output["childRunId"] = id
	return graphadvance.ResourceResult{Status: "WAITING", Message: "已关联项目操作，等待子运行。", Output: output}, nil
}

func (q *request) observeOperationApproval(r graphadvance.ResourceRequest, id string) (graphadvance.ResourceResult, error) {
	out := graphadvance.ResourceResult{Status: "WAITING", Output: r.Previous}
	if e := q.graphLock(); e != nil {
		return out, e
	}
	a, e := q.releaseRequestByID(id)
	if e != nil {
		return out, e
	}
	if a.Operation["nodeRunId"] != r.Step || a.Operation["parentRunId"] != r.Run || a.RequesterID != r.Actor {
		return out, graphadvance.ErrUnsupported
	}
	if r.Cancel || r.Expired {
		if a.Status == "PENDING" || a.Status == "APPROVED" {
			a.Status = "WITHDRAWN"
			if _, e = q.recordRelease(a, "release.withdraw"); e != nil {
				return out, e
			}
		}
		out.Status = "CANCELLED"
		if r.Expired {
			out.Status = "TIMED_OUT"
		}
		out.Message = "父运行已停止，审批不能再启动此操作。"
		return out, nil
	}
	policy, e := q.protectionFor(a.EnvironmentID)
	if e != nil {
		return out, e
	}
	status, e := q.displayReleaseState(a, policy)
	if e != nil {
		return out, e
	}
	if status != "PENDING" && status != "APPROVED" {
		out.Status = "FAILED"
		out.Message = "独立审批未通过或已失效。"
		out.Output["status"] = status
	}
	return out, nil
}

func (q *request) observeOperationChild(r graphadvance.ResourceRequest) (graphadvance.ResourceResult, error) {
	result := graphadvance.ResourceResult{Status: "WAITING", Output: r.Previous}
	rows, e := q.rows(`select c.status,n.output_json from execution_flow_runs c left join execution_node_runs n on n.run_id=c.id and n.node_type='END' and n.status='SUCCESS' where c.id=? and c.parent_run_id=? and c.deleted_at is null`, r.Child, r.Run)
	if e != nil {
		return result, e
	}
	if len(rows) != 1 {
		return result, graphadvance.ErrUnsupported
	}
	status := field(rows[0], "status")
	switch status {
	case "QUEUED", "WAITING", "RUNNING", "CANCEL_REQUESTED":
		if r.Cancel || r.Expired {
			_, e = q.exec("update execution_flow_runs set status='CANCEL_REQUESTED' where id=? and status in ('QUEUED','WAITING','RUNNING')", r.Child)
		}
		return result, e
	case "SUCCESS", "CANCELLED", "NEEDS_ATTENTION", "TIMED_OUT", "FAILED", "PARTIAL_FAILED", "SKIPPED":
	default:
		return result, graphadvance.ErrUnsupported
	}
	result.Status = status
	result.Output["status"], result.Output["childRunId"] = status, r.Child
	result.Message = "项目操作未成功，请查看子运行。"
	if status == "SUCCESS" {
		result.Message = "项目操作已完成。"
		raw, err := parseObject(rows[0]["output_json"])
		if err != nil {
			return result, err
		}
		for key, kind := range obj(at(r.Definition, "operationCall", "outputs")) {
			v := raw[key]
			typ, ok := kind.(string)
			if !ok || !flowsteps.PublicKey(key) || flowsteps.Sensitive(v) || !flowsteps.Scalar(typ, v) {
				continue
			}
			if s, ok := v.(string); ok && (strings.ContainsRune(s, 0) || redactLogText(s, nil) != s) {
				continue
			}
			result.Output[key] = v
		}
	} else if r.Expired && status != "NEEDS_ATTENTION" {
		result.Status = "TIMED_OUT"
	}
	return result, nil
}
