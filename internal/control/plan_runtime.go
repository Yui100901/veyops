package control

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/taskworker"
)

// Both the manual confirmation and scheduled slots compile from the locked
// version. Never use the editor's projection, or the union of all endpoints.
func (q *request) prepareOperationPlan(d, opts object, sel selectedHosts, targets []sshTarget, strategy any) (operationSubmission, error) {
	op := operationSubmission{kind: "OPERATION_PLAN", targets: targets}
	settings, project, environment, err := q.operationDefaults(sel)
	if err != nil {
		return op, err
	}
	op.project, op.environment = project, environment
	params := obj(opts["parameters"])
	if d["canvas"] == nil {
		exports, err := parameterExports(items(d["parameters"]), params)
		if err != nil {
			return op, err
		}
		op.payload = planPayload(d, opts, settings, exports, strategy)
		return op, nil
	}
	flow, err := selectedPlanFlow(d)
	if err != nil {
		return op, err
	}
	ids := make([]string, 0, len(targets))
	for _, target := range targets {
		ids = append(ids, target.ID)
	}
	slices.Sort(ids)
	if fixed := frozenServerIDs(flow, nil); len(ids) > 100 || len(fixed) > 0 && !slices.Equal(ids, fixed) {
		return op, reject(400, "请选择 1 至 100 台执行服务器，已固定服务器的方案须使用全部固定目标")
	}
	slug := "operations"
	id := field(d, "projectId")
	if id != "" {
		if project != nil && project != id {
			return op, reject(400, "执行方案与目标所属项目不一致")
		}
		if err = q.row("select slug from projects where id=? and deleted_at is null and id<>?", id, systemProject).Scan(&slug); errors.Is(err, sql.ErrNoRows) {
			return op, reject(409, "画布关联项目已不可用")
		} else if err != nil {
			return op, err
		}
		settings, op.project, _, err = q.operationDefaults(selectedHosts{ProjectIDs: []string{id}})
		if err != nil {
			return op, err
		}
	}
	if !validSetting("targetWorkspaceRoot", settings["targetWorkspaceRoot"]) {
		return op, reject(409, "执行工作区已不可用")
	}
	start := obj(findObject(items(flow["nodes"]), "type", "START")["start"])
	end := obj(findObject(items(flow["nodes"]), "type", "END")["finish"])
	if start != nil && !known(start, "execution", "variables", "environmentEntries", "sources", "artifacts", "workspaceRebuild") ||
		start["workspaceRebuild"] == true || len(items(start["sources"]))+len(items(start["artifacts"])) > 0 ||
		end != nil && !known(end, "workspaceRetention", "artifacts") || len(items(end["artifacts"])) > 0 {
		return op, reject(400, "此运维方案包含暂未接入的源码、产物或发布配置，无法执行")
	}
	vars, err := q.canvasEnvironment(id, slug, start, items(d["parameters"]), params)
	if err != nil {
		return op, err
	}
	chain, err := canvasCommands(flow, vars)
	if err != nil {
		return op, err
	}
	op.payload = planPayload(object{"chain": chain}, opts, settings, "", strategy)
	workspace := taskworker.CanvasWorkspace{Root: field(settings, "targetWorkspaceRoot"), Slug: slug, Retention: valueText(firstValue(end["workspaceRetention"], "KEEP_ON_FAILURE")), Variables: map[string]string{}}
	for key, v := range vars {
		workspace.Variables[key] = valueText(v)
	}
	var commands []taskworker.Step
	for _, n := range items(chain["nodes"]) {
		if at(n, "type") == "COMMAND" {
			commands = append(commands, taskworker.Step{Command: field(obj(n), "command"), Directory: field(obj(n), "directory")})
		}
	}
	if err := workspace.Validate(commands); err != nil {
		return op, reject(400, err.Error())
	}
	op.payload["canvasWorkspace"] = workspace
	op.payload["entryStartId"] = flow["id"]
	return op, nil
}

// Only declared overrides can cross the request boundary. The worker receives
// values, never shell snippets interpolated into the reviewed command.
func (q *request) canvasEnvironment(project, slug string, start object, params []any, values object) (object, error) {
	legacy, overrides := object{}, object{}
	for name, v := range values {
		if key, ok := strings.CutPrefix(name, "var:"); ok {
			if key == "" || !validParam(object{"type": "STRING"}, v) {
				return nil, reject(400, "运行变量值无效")
			}
			overrides[key] = v
		} else {
			legacy[name] = v
		}
	}
	resolved, err := resolvePlanValues(params, legacy)
	if err != nil {
		return nil, err
	}
	for k, v := range resolved {
		key := "OP_PARAM_" + k
		if _, dup := overrides[key]; dup {
			return nil, reject(400, "重复的运行变量")
		}
		overrides[key] = v
	}
	copyStart := maps.Clone(start)
	if len(overrides) > 0 {
		entries := slices.Clone(items(start["variables"]))
		for i, item := range entries {
			v := obj(item)
			key := field(v, "key")
			if x, ok := overrides[key]; ok && v["allowOverride"] == true && v["credentialId"] == nil {
				updated := maps.Clone(v)
				updated["value"] = x
				entries[i] = updated
				delete(overrides, key)
			}
		}
		if len(overrides) > 0 || start["environmentEntries"] != nil {
			return nil, reject(400, "仅允许覆盖所选入口声明的普通变量")
		}
		copyStart["variables"] = entries
	}
	env, _, err := q.controlRunEnvironment(project, slug, copyStart)
	if err != nil {
		return nil, err
	}
	if len(obj(env["secretVariables"])) > 0 {
		return nil, reject(400, "运维画布暂不支持敏感变量，不能仅传递部分配置")
	}
	vars := obj(env["variables"])
	return vars, nil
}

// Compile only single-successor paths with exclusive decisions. A fork cannot
// be serialized safely. JOIN is a pass-through after an exclusive decision.
func canvasCommands(flow, vars object) (object, error) {
	nodes, edges := []any{}, []any{}
	labels := map[string]map[string]string{}
	out := map[string]int{}
	commands := 0
	for _, raw := range items(flow["nodes"]) {
		n := obj(raw)
		id, kind := field(n, "id"), field(n, "type")
		v := object{"id": id, "type": kind, "name": n["name"]}
		fail := func() (object, error) {
			return nil, reject(400, fmt.Sprintf("节点「%s」的 %s 配置暂不支持在运维任务中执行", field(n, "name"), kind))
		}
		switch kind {
		case "START", "END", "JOIN":
		case "SHELL", "CHECK":
			s := obj(n["shell"])
			if !known(s, "command", "timeout", "directory", "continueOnFailure") || strings.TrimSpace(field(s, "command")) == "" {
				return fail()
			}
			v["type"], v["command"] = "COMMAND", s["command"]
			if s["directory"] != nil {
				v["directory"] = s["directory"]
			}
			if s["timeout"] != nil {
				v["timeout"] = s["timeout"]
			}
			if s["continueOnFailure"] == true {
				v["failurePolicy"] = "CONTINUE"
			}
			commands++
		case "CONDITION", "SWITCH":
			v["type"] = "CONDITION"
			c := obj(n["branch"])
			cases := map[string]string{}
			if kind == "SWITCH" {
				c = obj(n["switch"])
				for i, x := range items(c["cases"]) {
					cases["CASE:"+strconv.Itoa(i)] = valueText(x)
				}
			} else if c != nil {
				for _, x := range items(c["cases"]) {
					cases["CASE:"+field(obj(x), "id")] = field(obj(x), "value")
				}
			} else {
				c = obj(n["condition"])
				cases["TRUE"] = field(c, "value")
			}
			if c == nil || c["targetFact"] != nil && c["parameterKey"] != nil {
				return fail()
			}
			if fact := field(c, "targetFact"); fact == "OS" || fact == "PACKAGE_MANAGER" {
				v["fact"] = fact
			} else if x, ok := vars[field(c, "parameterKey")].(string); ok {
				v["value"] = x
			} else {
				return fail()
			}
			labels[id] = cases
		default:
			return fail()
		}
		nodes = append(nodes, v)
	}
	if commands == 0 {
		return nil, reject(400, "所选运维入口没有执行命令")
	}
	for _, raw := range items(flow["edges"]) {
		e := obj(raw)
		id, when := field(e, "from"), field(e, "when")
		link := object{"from": id, "to": e["to"]}
		out[id]++
		if cases := labels[id]; cases != nil {
			if value, ok := cases[when]; ok {
				link["when"] = value
			} else if when != "DEFAULT" && when != "FALSE" {
				return nil, reject(400, "运维条件出口无效")
			}
		} else if out[id] > 1 || when != "" {
			return nil, reject(400, "运维方案暂不支持并行出线或发布结果出线")
		}
		edges = append(edges, link)
	}
	return object{"nodes": nodes, "edges": edges}, nil
}

func operationSteps(payload object) []object {
	steps := []object{}
	nodes := items(payload["steps"])
	chain := obj(payload["operationChain"])
	if chain != nil {
		nodes = items(chain["nodes"])
	}
	for _, item := range nodes {
		s := obj(item)
		if chain == nil || s["type"] == "COMMAND" {
			steps = append(steps, object{"name": s["name"], "command": s["command"]})
		}
	}
	return steps
}
