package control

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
)

func (q *request) planVersion(id string, version any) (object, error) {
	rows, e := q.rows("select p.name,p.enabled,p.current_version,v.id,v.version,v.definition_json from operation_plans p left join operation_plan_versions v on v.plan_id=p.id and v.version=coalesce(?,p.current_version) where p.id=?", version, id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "运维方案不存在")
	}
	r := rows[0]
	if r["enabled"] != int64(1) {
		return nil, reject(400, "运维方案已禁用")
	}
	if r["id"] == nil {
		return nil, reject(404, "方案版本不存在")
	}
	d, e := parseObject(r["definition_json"])
	if e != nil {
		return nil, e
	}
	r["definition"] = d
	return r, nil
}
func (q *request) planEvent(id string, hosts []sshTarget) error {
	if id == "" {
		return nil
	}
	var host string
	e := q.row(`select l.server_id from service_monitor_events e join service_log_sources l on l.id=e.location_id join service_monitors m on m.id=l.monitor_id join servers h on h.id=l.server_id left join projects p on p.id=m.project_id left join services s on s.id=m.service_id where e.id=? and e.kind<>'HOST_RECOVERED' and p.deleted_at is null and s.archived_at is null`, id).Scan(&host)
	if errors.Is(e, sql.ErrNoRows) {
		return reject(404, "该监控事件已不可用")
	}
	if e != nil {
		return e
	}
	if len(hosts) != 1 || hosts[0].ID != host {
		return reject(409, "执行目标必须是告警所在服务器")
	}
	return nil
}
func (q *request) runPlan(id, action string) (any, error) {
	keys := []string{"serverIds", "groupIds", "tags", "projectIds", "environmentIds", "deploymentTargetIds", "savedTargetId", "confirmed", "expectedTargetHash", "strategy", "maxParallel", "failurePolicy", "timeout", "monitorEventId", "version", "parameters", "idempotencyKey", "expectedConfigurationHash", "expectedPlanRevision"}
	o, e := q.body(keys...)
	if e != nil {
		return nil, e
	}
	if o["confirmed"] != true || o["expectedPlanRevision"] != nil && !inRange(o["expectedPlanRevision"], 1, 2147483647, true) || o["version"] != nil && !inRange(o["version"], 1, 2147483647, true) || o["maxParallel"] != nil && !inRange(o["maxParallel"], 1, 100, true) || o["timeout"] != nil && !inRange(o["timeout"], 1, 3600, true) || o["parameters"] != nil && obj(o["parameters"]) == nil {
		return nil, reject(400, "执行参数无效")
	}
	for _, k := range []string{"expectedTargetHash", "expectedConfigurationHash"} {
		if o[k] != nil && !targetDigest.MatchString(field(o, k)) {
			return nil, reject(400, "预览校验值无效")
		}
	}
	event := field(o, "monitorEventId")
	if o["monitorEventId"] != nil {
		if _, e = uuid.Parse(event); e != nil {
			return nil, reject(400, "监控事件无效")
		}
	}
	strategy := firstValue(o["strategy"], "PARALLEL")
	if !slices.Contains([]string{"PARALLEL", "SEQUENTIAL"}, valueText(strategy)) || o["failurePolicy"] != nil && !slices.Contains([]string{"STOP", "CONTINUE"}, field(o, "failurePolicy")) || o["idempotencyKey"] != nil && !planKey.MatchString(field(o, "idempotencyKey")) {
		return nil, reject(400, "执行策略或确认参数无效")
	}
	sel, e := parseTargetSelection(o)
	if e != nil {
		return nil, e
	}
	version, e := q.planVersion(id, o["version"])
	if e != nil {
		return nil, e
	}
	if at(version["definition"], "canvas") != nil && q.api.SharedGraph != nil {
		if q.api.SharedGraph.Proxy == nil {
			return nil, reject(503, "项目执行图服务不可用")
		}
		o["version"] = version["version"]
		return graphInvocation{[]byte(encode(o))}, nil
	}
	return q.write(operator, false, func(q *request) (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		var confirmation any
		var requestHash string
		if key := field(o, "idempotencyKey"); action == "run" && key != "" {
			confirmation = "operation-plan:" + q.user.ID + ":" + key
			requestHash = selectionHash([]any{id, o})
			prior, e := q.rows("select id,payload_json,deleted_at from tasks where idempotency_key=?", confirmation)
			if e != nil {
				return nil, e
			}
			if len(prior) > 0 {
				payload, e := parseObject(prior[0]["payload_json"])
				if e != nil {
					return nil, e
				}
				if prior[0]["deleted_at"] != nil || payload["planConfirmationHash"] != requestHash {
					return nil, reject(409, "该确认已使用，请重新预览")
				}
				return q.operationResult(field(prior[0], "id"))
			}
		}
		// Lock the same row as Nest archive/update before choosing the default version.
		if _, e := q.exec("update operation_plans set enabled=enabled where id=?", id); e != nil {
			return nil, e
		}
		locked, e := q.planVersion(id, o["version"])
		if e != nil {
			return nil, e
		}
		if locked["id"] != version["id"] || o["expectedPlanRevision"] != nil && int64(o["expectedPlanRevision"].(float64)) != locked["current_version"].(int64) {
			return nil, reject(409, "方案版本已变化，请重新预览")
		}
		d := obj(locked["definition"])
		if d["canvas"] != nil && action == "run" && (confirmation == nil || o["expectedTargetHash"] == nil || o["expectedConfigurationHash"] == nil || o["expectedPlanRevision"] == nil || o["version"] == nil) {
			return nil, reject(409, "请先预览画布方案并确认当前版本和目标")
		}
		hosts, rule, e := q.resolveSelection(sel)
		if e != nil {
			return nil, e
		}
		if len(hosts) == 0 {
			return nil, reject(400, "请选择至少一台服务器")
		}
		if e = q.checkOperationTargets(hosts); e != nil {
			return nil, e
		}
		if e = q.planEvent(event, hosts); e != nil {
			return nil, e
		}
		snapshot, e := targetPreview(hosts, rule)
		if e != nil {
			return nil, e
		}
		if expected := field(o, "expectedTargetHash"); (action == "run" && rule != nil || expected != "") && snapshot["targetHash"] != expected {
			return nil, reject(409, "目标已变化，请重新预览")
		}
		op, e := q.prepareOperationPlan(d, o, sel, hosts, strategy)
		if e != nil {
			return nil, e
		}
		payload := op.payload
		hash := selectionHash([]any{locked["id"], locked["current_version"], snapshot["targetHash"], op.project, op.environment, event, payload})
		if action == "preview" {
			out := object{"version": locked["version"], "planRevision": locked["current_version"], "targetHash": snapshot["targetHash"], "configurationHash": hash}
			if d["canvas"] != nil {
				out["steps"] = operationSteps(payload)
			}
			return out, nil
		}
		if expected := field(o, "expectedConfigurationHash"); expected != "" && expected != hash {
			return nil, reject(409, "执行配置已变化，请重新预览")
		}
		if rule != nil {
			if _, e = q.exec("update saved_targets set confirmed_at=?,confirmed_json=? where id=?", now(), encode(snapshot["targets"]), rule["id"]); e != nil {
				return nil, e
			}
		}
		if confirmation != nil {
			payload["planConfirmationHash"] = requestHash
		}
		name := fmt.Sprintf("%s · v%v", firstValue(d["name"], locked["name"]), locked["version"])
		op.name, op.version, op.confirmation = name, locked["id"], confirmation
		task, e := q.enqueueOperation(op)
		if e != nil {
			return nil, e
		}
		if event != "" {
			if _, e = q.exec("insert into service_monitor_responses(id,event_id,plan_id,task_id,created_at) values(?,?,?,?,?)", task, event, id, task, now()); e != nil {
				return nil, e
			}
		}
		if e = q.audit("operation_plan.run", "task", task, object{"planId": id, "version": locked["version"]}); e != nil {
			return nil, e
		}
		return q.operationResult(task)
	})
}

func planPayload(d, o, settings object, env string, strategy any) object {
	steps := planSteps(d)
	for _, v := range steps {
		s := obj(v)
		s["command"] = env + field(s, "command")
	}
	policy := firstValue(o["failurePolicy"], settings["defaultOperationFailurePolicy"])
	if strategy == "PARALLEL" {
		policy = "CONTINUE"
	}
	payload := object{"strategy": strategy, "steps": steps, "failurePolicy": policy, "maxParallel": firstValue(o["maxParallel"], settings["defaultMaxParallelTargets"]), "timeout": firstValue(o["timeout"], settings["defaultOperationTimeoutSeconds"])}
	if c := obj(d["chain"]); c != nil {
		for _, v := range items(c["nodes"]) {
			if n := obj(v); n["type"] == "COMMAND" {
				n["command"] = env + field(n, "command")
			}
		}
		payload["operationChain"] = c
	}
	return payload
}
