package control

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
)

func canRetryTarget(task, target object) bool {
	return (task["task_type"] == "COMMAND" || task["task_type"] == "OPERATION_PLAN") && terminalTask(field(task, "status")) && task["status"] != "NEEDS_ATTENTION" && !strings.HasPrefix(field(task, "idempotency_key"), "ai-repair:") && !strings.HasPrefix(field(task, "idempotency_key"), "ai-action:") && target["serverId"] != nil && (target["status"] == "FAILED" && target["exitCode"] != nil || target["status"] == "CANCELLED" && target["startedAt"] == nil)
}
func (q *request) targetTask(id string) (object, object, error) {
	rows, e := q.rows("select task_type,name,status,created_by,project_id,service_id,environment_id,target_id,operation_plan_version_id,idempotency_key,payload_json from tasks where id=? and deleted_at is null", id)
	if e != nil {
		return nil, nil, e
	}
	if len(rows) == 0 {
		return nil, nil, reject(404, "任务不存在")
	}
	p, e := parseObject(rows[0]["payload_json"])
	return rows[0], p, e
}

const targetRead = `select id,server_id as "serverId",server_name_snapshot as "serverName",host_snapshot as host,status,exit_code as "exitCode",started_at as "startedAt",finished_at as "finishedAt",error_summary as "errorSummary",result_json from task_targets where task_id=?`

func (a *API) taskTargetRoutes(r chi.Router) {
	a.route(r, "GET", "tasks/{id}/targets", 200, signed, func(q *request) (any, error) {
		id := chi.URLParam(q.Request, "id")
		task, p, e := q.targetTask(id)
		if e != nil {
			return nil, e
		}
		if task["task_type"] == "NODE_ACTION" {
			targets, e := q.nodeTaskTargets(id)
			if e != nil {
				return nil, e
			}
			meta := object{"id": id, "status": task["status"], "createdBy": task["created_by"], "nodeAction": p["nodeAction"]}
			return targets, q.deviceTaskPermissions(meta, targets)
		}
		versioned := map[string]bool{}
		for _, v := range items(p["targets"]) {
			t := obj(v)
			versioned[field(t, "id")] = field(t, "credentialNonce") != ""
		}
		rows, e := q.rows(targetRead+" order by server_name_snapshot,id", id)
		if e != nil {
			return nil, e
		}
		if p["commandBatch"] != nil {
			order := map[string]int{}
			for i, v := range items(p["targets"]) {
				order[field(obj(v), "id")] = i
			}
			slices.SortStableFunc(rows, func(a, b object) int { return order[field(a, "serverId")] - order[field(b, "serverId")] })
		}
		for _, v := range rows {
			res, e := parseObject(v["result_json"])
			if e != nil {
				return nil, e
			}
			if v["result_json"] == nil {
				v["sshFailure"] = nil
			} else if val, ok := res["sshFailure"]; ok {
				v["sshFailure"] = val
			}
			delete(v, "result_json")
			v["canRetry"] = (q.user.Role == "ADMIN" || q.user.Role == "OPERATOR" && q.user.ID == task["created_by"]) && p["interactive"] != true && versioned[field(v, "serverId")] && canRetryTarget(task, v) && (p["commandBatch"] == nil || v["status"] == "FAILED")
		}
		return rows, nil
	})
	a.route(r, "GET", "tasks/{id}/steps", 200, signed, func(q *request) (any, error) {
		id := chi.URLParam(q.Request, "id")
		var exists bool
		if e := q.row("select exists(select 1 from tasks where id=? and deleted_at is null)", id).Scan(&exists); e != nil {
			return nil, e
		}
		if !exists {
			return nil, reject(404, "任务不存在")
		}
		rows, e := q.rows(`select id,task_target_id as "targetId",execution_target_key as "serverId",step_key as key,step_order as "order",status,exit_code as "exitCode",started_at as "startedAt",finished_at as "finishedAt",input_json from task_steps where task_id=? order by step_order,id`, id)
		if e != nil {
			return nil, e
		}
		for _, s := range rows {
			v, e := parseObject(s["input_json"])
			if e != nil {
				return nil, e
			}
			s["name"] = firstValue(v["name"], s["key"])
			delete(s, "input_json")
		}
		return rows, nil
	})
	a.route(r, "POST", "tasks/{id}/targets/{targetId}/retry", 201, operator, retryTarget)
}

func retryTarget(q *request) (any, error) {
	o, e := q.body("confirmed")
	if e != nil {
		return nil, e
	}
	if o["confirmed"] != true {
		return nil, reject(400, "必须确认重试")
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	id, targetID := chi.URLParam(q.Request, "id"), chi.URLParam(q.Request, "targetId")
	task, p, e := q.targetTask(id)
	if e != nil {
		return nil, e
	}
	if e = q.checkOwner(task["created_by"]); e != nil {
		return nil, e
	}
	rows, e := q.rows(targetRead+" and id=?", id, targetID)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "任务目标不存在")
	}
	t := rows[0]
	if p["commandBatch"] != nil && t["status"] != "FAILED" || !canRetryTarget(task, t) || p["interactive"] == true {
		return nil, reject(409, "此目标的执行结果不允许重试")
	}
	key := "retry:" + targetID
	prior, e := q.rows("select id,deleted_at from tasks where idempotency_key=?", key)
	if e != nil {
		return nil, e
	}
	if len(prior) > 0 {
		if prior[0]["deleted_at"] != nil {
			return nil, reject(409, "重试任务已删除")
		}
		return q.operationResult(field(prior[0], "id"))
	}
	var original sshTarget
	for _, v := range items(p["targets"]) {
		if at(v, "id") == t["serverId"] {
			if e = json.Unmarshal([]byte(encode(v)), &original); e != nil {
				return nil, e
			}
			break
		}
	}
	if original.Nonce == "" {
		return nil, reject(409, "原任务缺少可核对的 SSH 快照")
	}
	if e = q.frozenHost(original); e != nil {
		var expected *problem
		if errors.As(e, &expected) {
			return nil, reject(409, "服务器或 SSH 凭据已变化，请重新选择目标")
		}
		return nil, e
	}
	if proj := field(task, "project_id"); proj != "" {
		if e = q.project(proj); e != nil {
			var expected *problem
			if errors.As(e, &expected) {
				return nil, reject(409, "任务关联项目不可用")
			}
			return nil, e
		}
	}
	name := field(task, "name")
	if !strings.HasPrefix(name, "重试 · ") {
		name = "重试 · " + name
	}
	delete(p, "commandBatch")
	p["strategy"], p["maxParallel"], p["retryOf"] = "SEQUENTIAL", 1, object{"taskId": id, "targetId": targetID}
	retry, e := q.enqueueOperation(operationSubmission{kind: field(task, "task_type"), name: name, project: task["project_id"], environment: task["environment_id"], service: task["service_id"], target: task["target_id"], version: task["operation_plan_version_id"], confirmation: key, payload: p, targets: []sshTarget{original}})
	if e != nil {
		return nil, e
	}
	if e = q.audit("task.target.retry", "task", retry, object{"originalTaskId": id, "originalTargetId": targetID}); e != nil {
		return nil, e
	}
	return q.operationResult(retry)
}
