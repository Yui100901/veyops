package control

import (
	"encoding/json"
	"regexp"
	"slices"

	"github.com/go-chi/chi/v5"
)

var confirmationKey = regexp.MustCompile("^[a-zA-Z0-9_-]{16,100}$")
var targetDigest = regexp.MustCompile("^[a-f0-9]{64}$")
var secretAssignment = regexp.MustCompile(`(?i)(?:password|api[_-]?key|access[_-]?token|secret)[\s\p{Z}]*[=:][\s\p{Z}]*[^\s\p{Z}]+`)

func reusableCommand(p object) string {
	steps := items(p["steps"])
	if p["commandBatch"] != nil || len(steps) != 1 || p["interactive"] == true || p["commandTemplate"] != nil || p["graphModule"] != nil || p["aiRepair"] != nil || p["environment"] != nil {
		return ""
	}
	s := field(obj(steps[0]), "command")
	if secretAssignment.MatchString(s) {
		return ""
	}
	return s
}

func (a *API) commandSubmissions(r chi.Router) {
	a.route(r, "POST", "commands/execute", 201, operator, submitCommand)
	a.route(r, "GET", "commands/executions", 200, signed, func(q *request) (any, error) {
		rows, e := q.rows("select " + operationColumns + " from tasks where task_type='COMMAND' and deleted_at is null order by created_at desc limit 100")
		if e != nil {
			return nil, e
		}
		for i, row := range rows {
			rows[i], e = operationView(row, false)
			if e != nil {
				return nil, e
			}
		}
		return rows, nil
	})
	a.route(r, "GET", "tasks/{id}/command-reuse", 200, operator, func(q *request) (any, error) {
		rows, e := q.rows("select task_type,created_by,name,payload_json from tasks where id=? and deleted_at is null", chi.URLParam(q.Request, "id"))
		if e != nil {
			return nil, e
		}
		if len(rows) == 0 {
			return nil, reject(404, "任务不存在")
		}
		row := rows[0]
		if q.user.Role != "ADMIN" && q.user.ID != row["created_by"] {
			return nil, reject(403, "仅执行者和管理员可以沿用该命令")
		}
		var p object
		if e = json.Unmarshal([]byte(field(row, "payload_json")), &p); e != nil {
			return nil, e
		}
		cmd := reusableCommand(p)
		if row["task_type"] != "COMMAND" || cmd == "" {
			return nil, reject(400, "该任务没有可沿用的临时命令")
		}
		ids := []string{}
		members := []member{}
		for _, v := range items(p["targets"]) {
			h := obj(v)
			ids = append(ids, field(h, "id"))
			members = append(members, member{field(h, "id"), field(h, "name"), field(h, "host")})
		}
		out := object{"name": row["name"], "command": cmd, "previousTargets": members, "selection": firstValue(at(p, "commandSelection", "targets"), object{"serverIds": ids})}
		for _, k := range []string{"strategy", "timeout", "maxParallel", "failurePolicy"} {
			if v := p[k]; v != nil {
				out[k] = v
			}
		}
		if hash := at(p, "commandSelection", "confirmedTargetHash"); hash != nil {
			out["previousTargetHash"] = hash
		}
		return out, nil
	})
}

func submitCommand(q *request) (any, error) {
	o, e := q.body(append(slices.Clone(targetKeys), "confirmed", "expectedTargetHash", "confirmationId", "command", "name", "interactive", "strategy", "maxParallel", "failurePolicy", "timeout")...)
	if e != nil {
		return nil, e
	}
	result, e := q.submitCommandInput(o)
	if e == nil && q.user.Restricted {
		return selectFields(obj(result), "id", "status"), nil
	}
	return result, e
}

// Both the operator form and a confirmed AI proposal use the same validation,
// authorization transaction, target snapshot and queue.
func (q *request) submitCommandInput(o object) (any, error) {
	return q.submitCommandWithSource(o, nil, nil)
}
func (q *request) submitCommandWithSource(o object, source *nodeActionSource, rollout *nodeActionPolicy) (any, error) {
	s, e := parseTargetSelection(o)
	if e != nil {
		return nil, e
	}
	if q.user.Restricted {
		if e := q.authorizeCommandSelection(s); e != nil {
			return nil, e
		}
	}
	cmd, name := field(o, "command"), field(o, "name")
	if o["confirmed"] != true || !validText(cmd, 1, 65536) || o["name"] != nil && !validText(name, 1, 120) {
		return nil, reject(400, "请确认命令和目标，名称与命令须为有效文本")
	}
	for k, maxValue := range map[string]int{"timeout": 3600, "maxParallel": 100} {
		if v, ok := o[k]; ok {
			n, ok := v.(float64)
			if !ok || n != float64(int(n)) || n < 1 || n > float64(maxValue) {
				return nil, reject(400, "执行参数无效")
			}
		}
	}
	strategy := firstValue(o["strategy"], "PARALLEL")
	policy := o["failurePolicy"]
	batched := strategy == "BATCHED" && source != nil && rollout != nil && rollout.Strategy == "BATCHED" && rollout.valid(true)
	if (!batched && strategy != "PARALLEL" && strategy != "SEQUENTIAL") || (policy != nil && policy != "CONTINUE" && policy != "STOP") {
		return nil, reject(400, "执行策略无效")
	}
	if v := o["interactive"]; v != nil {
		if _, ok := v.(bool); !ok {
			return nil, reject(400, "交互模式无效")
		}
	}
	expected, token := field(o, "expectedTargetHash"), field(o, "confirmationId")
	if o["confirmationId"] != nil && !confirmationKey.MatchString(token) || o["expectedTargetHash"] != nil && !targetDigest.MatchString(expected) {
		return nil, reject(400, "确认参数无效")
	}
	if expected == "" && (s.Source != "" || token != "" || s.Saved != "" || len(s.GroupIDs)+len(s.Tags)+len(s.ProjectIDs)+len(s.EnvironmentIDs)+len(s.DeploymentIDs) > 0) {
		return nil, reject(400, "请先预览所选目标")
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	var key any
	var hash string
	if token != "" {
		prefix := "command-confirm:"
		parts := []any{o["sourceTaskId"], o["serverIds"], expected, cmd, o["name"], strategy, o["maxParallel"], policy, o["timeout"], o["interactive"]}
		if batched {
			parts = append(parts, rollout)
		}
		if s.Source != "" {
			prefix = "source-command:"
			rows, e := q.rows("select created_by from tasks where id=? and deleted_at is null", s.Source)
			if e != nil {
				return nil, e
			}
			if len(rows) == 0 {
				return nil, reject(404, "任务不存在")
			}
			if q.user.Role != "ADMIN" && rows[0]["created_by"] != q.user.ID {
				return nil, reject(403, "只能沿用自己的任务")
			}
		} else {
			for _, k := range []string{"groupIds", "tags", "savedTargetId", "projectIds", "environmentIds", "deploymentTargetIds"} {
				parts = append(parts, o[k])
			}
		}
		key = prefix + q.user.ID + ":" + token
		hash = selectionHash(parts)
		rows, e := q.rows("select id,payload_json,deleted_at from tasks where idempotency_key=?", key)
		if e != nil {
			return nil, e
		}
		if len(rows) > 0 {
			var p object
			if e = json.Unmarshal([]byte(field(rows[0], "payload_json")), &p); e != nil {
				return nil, e
			}
			if rows[0]["deleted_at"] != nil || at(p, "commandSelection", "confirmationHash") != hash {
				return nil, reject(409, "该确认已使用，请重新预览")
			}
			return q.operationResult(field(rows[0], "id"))
		}
	}
	targets, rule, e := q.resolveCommandSelection(s)
	if e != nil {
		return nil, e
	}
	if len(targets) == 0 {
		return nil, reject(400, "常用目标当前未匹配到启用的服务器")
	}
	if q.user.Restricted {
		for _, target := range targets {
			if !slices.Contains(s.ServerIDs, target.ID) {
				return nil, reject(403, "命令目标超出授权范围")
			}
		}
	}
	preview, e := targetPreview(targets, rule)
	if e != nil {
		return nil, e
	}
	if expected != "" && preview["targetHash"] != expected {
		return nil, reject(409, "目标或 SSH 配置已变化，请重新预览确认")
	}
	if rule != nil {
		if _, e = q.exec("update saved_targets set confirmed_at=?,confirmed_json=? where id=?", now(), encode(preview["targets"]), rule["id"]); e != nil {
			return nil, e
		}
	}
	settings, project, env, e := q.operationDefaults(s)
	if e != nil {
		return nil, e
	}
	selection := object{}
	for _, k := range targetKeys {
		if v, ok := o[k]; ok && k != "sourceTaskId" {
			selection[k] = v
		}
	}
	metadata := object{"targets": selection}
	if expected != "" {
		metadata["confirmedTargetHash"] = expected
	}
	if key != nil {
		metadata["confirmationHash"] = hash
	}
	if strategy == "PARALLEL" {
		policy = "CONTINUE"
	}
	payload := object{"steps": []object{{"name": "执行命令", "command": cmd}}, "strategy": strategy, "failurePolicy": firstValue(policy, settings["defaultOperationFailurePolicy"]), "timeout": firstValue(o["timeout"], settings["defaultOperationTimeoutSeconds"]), "maxParallel": firstValue(o["maxParallel"], settings["defaultMaxParallelTargets"]), "commandSelection": metadata}
	if q.user.Restricted {
		scope, err := q.resourceScopeFor(q.user.ID)
		if err != nil {
			return nil, err
		}
		if !scope.Restricted {
			return nil, reject(403, "命令授权已变化")
		}
		payload["accessRevision"] = scope.Revision
	}
	if source != nil {
		payload["nodeSource"] = source
		if batched {
			payload["commandBatch"] = rollout
		}
	}
	audit := object{"targetCount": len(targets)}
	if s.Source != "" {
		audit["sourceTaskId"] = s.Source
		payload["sourceTaskId"] = s.Source
	}
	if o["interactive"] == true {
		payload["interactive"] = true
	}
	if name == "" {
		name = "临时命令"
	}
	id, e := q.enqueueOperation(operationSubmission{kind: "COMMAND", name: name, confirmation: key, payload: payload, targets: targets, project: project, environment: env})
	if e != nil {
		return nil, e
	}
	if batched {
		if e = q.createBatches(id, rollout.batches(len(targets))); e != nil {
			return nil, e
		}
	}
	if e = q.audit("command.execute", "task", id, audit); e != nil {
		return nil, e
	}
	return q.operationResult(id)
}
