package control

import (
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"maps"
	"strings"
)

func (call operationInvocation) public() object {
	return object{"operationId": call.ID, "revision": call.Revision, "source": call.Source, "callerProjectId": optionalString(call.Caller.Project), "callerFlowId": optionalString(call.Caller.Flow), "parentRunId": optionalString(call.Parent), "nodeRunId": optionalString(call.Step)}
}

func (q *request) invokeProjectOperation() (any, error) {
	commit := strings.HasSuffix(q.URL.Path, "/run")
	keys := []string{"revision", "parameters", "sceneId"}
	if commit {
		keys = append(keys, "idempotencyKey", "expectedConfigurationHash", "reason")
	}
	b, e := q.nodeBody(keys...)
	if e != nil {
		return nil, e
	}
	var rev int64
	if nodeDecode(b["revision"], &rev) != nil || rev < 1 || b["parameters"] != nil && obj(b["parameters"]) == nil || b["sceneId"] != nil && field(b, "sceneId") == "" {
		return nil, reject(400, "操作修订、场景或参数格式无效")
	}
	project := q.graphProject()
	id := chi.URLParam(q.Request, "operation")
	key, expected := field(b, "idempotencyKey"), field(b, "expectedConfigurationHash")
	if commit && (!graphRunKey.MatchString(key) || !planHash.MatchString(expected)) {
		return nil, reject(400, "请预览项目操作后再提交")
	}
	var in scopedRun
	var run string
	result, e := q.graphGitTransaction(&in.graphStart, commit, func(q *request) (any, error) {
		if commit {
			if err := q.lockRunProject(project); err != nil {
				return nil, err
			}
		}
		op, e := q.operationByID(id)
		if e != nil {
			return nil, e
		}
		if project != op.Project {
			return nil, grantDenied()
		}
		stamp, e := q.operationAccess(op, rev, "MANUAL", operationCaller{})
		if e != nil {
			return nil, e
		}
		if in.operation == nil {
			in = scopedRun{graphStart: op.source("MANUAL"), environmentID: op.Environment, serverID: op.Server}
			in.operation = &operationInvocation{ID: id, Revision: rev, Source: "MANUAL", ActorRevision: stamp}
			in.inputs, e = op.arguments(obj(b["parameters"]), field(b, "sceneId"), nil)
			if e != nil {
				return nil, e
			}
		} else if stamp != in.operation.ActorRevision {
			return nil, grantDenied()
		}
		if commit {
			in.key = key
			in.hash = selectionHash([]any{"operation", in.operation, in.inputs, expected})
			rows, e := q.rows("select id,request_hash,deleted_at from execution_flow_runs where project_id=? and created_by=? and idempotency_key=?", project, q.user.ID, key)
			if e != nil {
				return nil, e
			}
			if len(rows) > 0 {
				if rows[0]["request_hash"] != in.hash || rows[0]["deleted_at"] != nil {
					return nil, reject(409, "此标识已用于其他提交")
				}
				run = field(rows[0], "id")
				return nil, nil
			}
		}
		p, v, e := q.operationPlan(&in, commit)
		if e != nil {
			return nil, e
		}
		if !commit {
			copy := selectFields(v, "configurationHash", "protected", "environmentId", "serverId", "steps", "approvalBlockedReason", "baseline")
			copy["operationId"], copy["name"], copy["revision"], copy["version"] = id, op.Name, rev, op.Version
			copy["plan"] = p.preview
			return copy, nil
		}
		if v["configurationHash"] != expected {
			return nil, reject(409, "操作、传参或目标已变化，请重新预览")
		}
		in.expected = expected
		if v["protected"] == true {
			reason, e := releaseNote(b, "reason", true)
			if e != nil {
				return nil, e
			}
			return q.operationRelease(&in, reason)
		}
		run = uuid.NewString()
		return nil, q.insertOperation(&in, p, v, run)
	})
	if e != nil || run == "" {
		return result, e
	}
	if e = q.api.graphRunner().Advance(q.Context(), run); e != nil {
		return nil, e
	}
	return readSnapshot(operator, func(q *request) (any, error) { return q.graphRunDetail(project, run) })(q)
}

func (q *request) insertOperation(in *scopedRun, p *controlRunPlan, preview object, run string) error {
	if in.environmentID != "" {
		return q.insertScopedRun(in, p, preview, run)
	}
	return q.insertControlRun(in.graphStart, p, run)
}

func (q *request) operationRelease(in *scopedRun, reason string) (any, error) {
	env, _, err := q.checkRunAccess(q.user.ID, in.environmentID, in.flowID, in.serverID)
	if err != nil {
		return nil, err
	}
	inputs := maps.Clone(in.inputs)
	delete(inputs, "serverIds")
	b := object{"environmentId": env.ID, "serverId": in.serverID, "flowId": in.flowID, "version": in.version, "inputs": inputs, "expectedConfigurationHash": in.expected, "idempotencyKey": in.key, "reason": reason, "operation": in.operation}
	hash := selectionHash([]any{"access/run", env.ID, in.flowID, in.version, in.inputs, in.expected})
	return q.newRelease(in, env, selectionHash([]string{hash, reason}), reason, encode(b))
}

func (q *request) currentOperationRelease(r releaseRequest) bool {
	in, e := q.replayReleaseInput(r)
	if e != nil || in.operation == nil {
		return false
	}
	actor := *q
	actor.user = User{ID: r.RequesterID}
	_, e = actor.recheckOperation(in.graphStart, &r)
	if e != nil {
		return false
	}
	_, e = actor.currentRunPublication(in.graphStart, false)
	return e == nil
}

func (q *request) recheckOperation(in graphStart, approval *releaseRequest) (projectOperation, error) {
	call := in.operation
	op, e := q.operationByID(call.ID)
	if e != nil {
		return op, e
	}
	stamp, e := q.operationAccess(op, call.Revision, call.Source, call.Caller)
	if e != nil {
		return op, e
	}
	if stamp != call.ActorRevision || in.project != op.Project || in.flowID != op.Flow || in.version != op.Version || call.Deadline > 0 && call.Deadline <= now() {
		return op, reject(409, "项目操作已过期或调用范围变化")
	}
	if call.Source == "MANUAL" {
		if in.triggerType != "" || call.Step != "" || call.Parent != "" {
			return op, grantDenied()
		}
		return op, nil
	}
	if in.triggerType != "FLOW_CALL" || in.triggerRule != op.ID || in.ruleVersion != op.Revision || call.Parent == "" || call.Step == "" {
		return op, grantDenied()
	}
	rows, e := q.rows(`select n.status,n.output_json from execution_flow_runs p join execution_node_runs n on n.run_id=p.id
 where p.id=? and p.project_id=? and p.flow_id=? and p.created_by=? and p.status in ('QUEUED','RUNNING','WAITING') and p.deleted_at is null
 and n.id=? and n.node_type='FLOW_CALL' and n.child_run_id is null`, call.Parent, call.Caller.Project, call.Caller.Flow, q.user.ID, call.Step)
	if e != nil {
		return op, e
	}
	if len(rows) != 1 {
		return op, reject(409, "父运行已取消、超时或已调用")
	}
	if approval != nil {
		output, err := parseObject(rows[0]["output_json"])
		if err != nil || rows[0]["status"] != "WAITING" || output["approvalId"] != approval.ID {
			return op, reject(409, "父运行不再等待此审批")
		}
	} else if rows[0]["status"] != "PENDING" {
		return op, grantDenied()
	}
	return op, nil
}

func (q *request) prepareOperationRecord(in graphStart, p *controlRunPlan, t int64) error {
	op, e := q.recheckOperation(in, p.approval)
	if e != nil {
		return e
	}
	if op.Environment != field(p.snapshot, "resourceEnvironmentId") || op.Server != p.server {
		return grantDenied()
	}
	// All admissions use the same dependency graph lock, so queued children
	// count against capacity before the first worker can observe them.
	var count int
	if e = q.row(`select count(*) from project_operation_calls c join execution_flow_runs r on r.id=c.run_id
 where c.operation_id=? and r.status in ('QUEUED','RUNNING','WAITING','CANCEL_REQUESTED')`, op.ID).Scan(&count); e != nil {
		return e
	}
	if count >= op.Concurrent {
		return reject(409, "项目操作已达到并发上限")
	}
	call := in.operation
	m := call.public()
	until := t + op.Timeout*1000
	if call.Deadline > 0 {
		until = min(until, call.Deadline)
	}
	m["name"], m["deadlineAt"], m["version"], m["projectId"] = op.Name, until, op.Version, op.Project
	m["parameters"] = at(p.snapshot, "simplified", "environment", "runtimeInputs")
	m["sceneId"] = in.inputs["sceneId"]
	p.snapshot["operation"] = m
	if call.Source == "FLOW_CALL" {
		// A call is not a build-source lineage. Each project has its own source sequence.
		p.snapshot["trigger"] = object{"id": op.ID, "kind": "FLOW_CALL", "triggeredAt": t, "parentRunId": call.Parent, "callerFlowId": call.Caller.Flow}
	}
	return nil
}

func (q *request) recordOperationRun(in graphStart, p *controlRunPlan, run string, t int64) error {
	call := in.operation
	if call.Parent != "" {
		if _, e := q.exec("update execution_flow_runs set parent_run_id=? where id=?", call.Parent, run); e != nil {
			return e
		}
		link, e := q.exec(`update execution_node_runs set child_run_id=? where id=? and run_id=? and child_run_id is null and status in ('PENDING','WAITING')`, run, call.Step, call.Parent)
		if e != nil {
			return e
		}
		if n, e := link.RowsAffected(); e != nil || n != 1 {
			return reject(409, "调用步骤已处理，无法重复创建")
		}
	}
	_, e := q.exec(`insert into project_operation_calls(run_id,operation_id,revision,project_id,flow_id,graph_version,actor_id,source,caller_project_id,parent_run_id,node_run_id,contract_json,inputs_json,created_at,deadline_at)
 select ?,id,revision,project_id,?,?,?,?,?,?,?,contract_json,?,?,? from project_operations where id=? and revision=?`, run, in.flowID, in.version, q.user.ID, call.Source, optionalString(call.Caller.Project), optionalString(call.Parent), optionalString(call.Step), encode(at(p.snapshot, "operation", "parameters")), t, at(p.snapshot, "operation", "deadlineAt"), call.ID, call.Revision)
	if e != nil {
		return e
	}
	return q.audit("project.operation.invoke", "project-operation", call.ID, object{"runId": run, "parentRunId": optionalString(call.Parent), "revision": call.Revision, "version": in.version, "source": call.Source})
}

func (q *request) validOperationRule(o *flowActionOrigin) bool {
	op, e := q.operationByID(o.Rule)
	if e != nil || op.Project != o.Project || op.Flow != o.Entry || op.Version != o.Version {
		return false
	}
	rows, e := q.rows(`select p.project_id,p.flow_id from project_operation_calls c join execution_flow_runs p on p.id=c.parent_run_id join execution_node_runs n on n.id=c.node_run_id and n.run_id=p.id
 where c.run_id=? and c.operation_id=? and c.revision=? and c.actor_id=? and c.source='FLOW_CALL' and c.deadline_at>? and n.child_run_id=c.run_id and n.status='WAITING' and p.status in ('RUNNING','WAITING')`, o.Run, o.Rule, o.RuleVersion, q.user.ID, now())
	if e != nil || len(rows) != 1 {
		return false
	}
	_, e = q.operationAccess(op, o.RuleVersion, "FLOW_CALL", operationCaller{field(rows[0], "project_id"), field(rows[0], "flow_id")})
	return e == nil
}
