package control

import (
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
)

// The model cannot supply edges, node keys, publication settings, or a
// persisted version. Go constructs a single reviewable flow.
type agentFlow struct {
	nodes, edges []object
	column, row  int
}

func (g *agentFlow) node(typ, name string) object {
	n := object{"id": "ai-" + uuid.NewString(), "type": typ, "name": name, "position": object{"x": 48 + 228*g.column, "y": 48 + 132*g.row}}
	if typ != "START" && typ != "END" && typ != "CONDITION" {
		n["operation"], n["type"] = typ, "FUNCTION"
	}
	g.nodes = append(g.nodes, n)
	g.column++
	return n
}

func (g *agentFlow) add(typ, name string) object {
	n := g.node(typ, name)
	if len(g.nodes) > 1 {
		g.edges = append(g.edges, object{"from": g.nodes[len(g.nodes)-2]["id"], "to": n["id"]})
	}
	return n
}
func (g *agentFlow) canvas() (object, error) {
	fragment := object{"model": "FLOW_V2", "nodes": g.nodes, "edges": g.edges, "templates": []any{}, "endpoints": []object{{"startId": g.nodes[0]["id"], "endId": g.nodes[len(g.nodes)-1]["id"]}}}
	return parseObject(encode(fragment))
}

const suggestPlanTool = "suggest_operation_plan"

func agentPlanSchema(extended bool) object {
	text := object{"type": "string"}
	step := object{"type": "object", "additionalProperties": false, "required": []string{"name", "command"}, "properties": object{
		"name": text, "command": text, "timeout": object{"type": "integer", "minimum": 1, "maximum": 3600},
	}}
	schema := object{"type": "function", "function": object{
		"name": suggestPlanTool, "description": "建议已有方案时只填 operationPlanId。创建待审阅的运维方案时填 name 和 steps，每步只写一条非交互 Shell 脚本。目标 Shell 未知时使用 POSIX sh 和 set -eu，避免依赖 pipefail。按需用脚本识别系统发行版和包管理器。服务器可不选，草稿不会直接执行。",
		"parameters": object{"type": "object", "additionalProperties": false, "properties": object{"operationPlanId": text, "name": text, "description": text, "osRequirements": text, "serverIds": object{"type": "array", "items": text, "uniqueItems": true, "maxItems": 100},
			"steps": object{"type": "array", "minItems": 1, "maxItems": 20, "items": step}}},
	}}
	if extended {
		props := obj(at(schema, "function", "parameters", "properties"))
		props["condition"] = planConditionSchema()
		obj(step["properties"])["failurePolicy"] = object{"type": "string", "enum": []string{"STOP", "CONTINUE"}, "description": "默认 STOP。只有用户明确要求失败后继续的步骤才用 CONTINUE。"}
		obj(props["steps"])["description"] = "普通步骤或条件汇合后的步骤。仅有条件分支时可省略。"
	}
	return schema
}

func (turn *chatTurn) planTools(q *request, name string, args object, scopes map[string]proposalScope) (any, error) {
	invalid := reject(400, "请核对方案与步骤，移除明文凭据")
	if name == suggestPlanTool && args["operationPlanId"] != nil && (args["steps"] != nil || args["condition"] != nil) && q.user.Role != "VIEWER" {
		return nil, draftInputHint("推荐已有方案时只传 operationPlanId。新建方案草稿只需 name 和步骤，请省略 operationPlanId。")
	}
	if name == "list_operation_plans" || args["operationPlanId"] != nil {
		id := field(args, "operationPlanId")
		if name == "list_operation_plans" && len(args) != 0 || name != "list_operation_plans" && (!known(args, "operationPlanId") || !agentPolicyID(id)) {
			return nil, invalid
		}
		if v := field(turn.page, "operationPlanId"); v != "" {
			if id != "" && id != v {
				return nil, invalid
			}
			id = v
		}
		rows, err := q.rows(`select p.id,p.name,p.category,p.current_version as version,v.definition_json
        from operation_plans p join operation_plan_versions v on v.plan_id=p.id and v.version=p.current_version
        where p.enabled=1 and (?='' or p.id=?) order by p.name,p.id limit 200`, id, id)
		if err != nil {
			return nil, err
		}
		out := []object{}
		for _, r := range rows {
			d, err := parseObject(r["definition_json"])
			if err != nil {
				return nil, err
			}
			project := field(d, "projectId")
			if turn.project != "" && project != "" && turn.project != project {
				continue
			}
			if turn.page["version"] != nil && encode(turn.page["version"]) != encode(r["version"]) {
				continue
			}
			if checkToolScope(scopes, name, project, nil, nil) != nil || checkToolScope(scopes, "get_operation_plan", project, nil, nil) != nil {
				continue
			}
			if project != "" {
				if err = q.project(project); err != nil {
					var p *problem
					if errors.As(err, &p) && p.status == 404 {
						continue
					}
					return nil, err
				}
			}
			delete(r, "definition_json")
			out = append(out, r)
		}
		if name == "list_operation_plans" {
			return out, nil
		}
		if len(out) != 1 {
			return nil, reject(404, "未找到可用的运维方案")
		}
		return object{"kind": "RECOMMENDATION", "plan": out[0]}, nil
	}
	if q.user.Role == "VIEWER" || encodedModelData(args, turn.route.redactions...) != encode(args) {
		return nil, invalid
	}
	extended := turn.operationPlanContext()
	if !known(args, "name", "description", "osRequirements", "serverIds", "steps", "condition") || !extended && args["condition"] != nil || !draftName(args) ||
		!stringField(args, "description", 0, 2000, true) || !stringField(args, "osRequirements", 0, 200, true) {
		return nil, draftInputHint("新方案需要 1 到 100 字的 name。description 最多 2000 字，osRequirements 是不超过 200 字的说明字符串，未指定目标时省略 serverIds。")
	}
	if !optionalDraftList(args, "steps", 20) || len(items(args["steps"])) == 0 && (args["condition"] == nil || args["steps"] != nil) {
		return nil, draftInputHint("steps 需要 1 到 20 个步骤，每个步骤填写 name 和 command。只有条件分支时可以省略 steps。")
	}
	ids, err := agentGraphIDs(args, "serverIds")
	if err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		if err = checkToolScope(scopes, "list_servers", turn.project, ids, nil); err != nil {
			return nil, err
		}
		if err = checkToolScope(scopes, name, turn.project, ids, nil); err != nil {
			return nil, err
		}
		for _, id := range ids {
			if turn.page["kind"] == "COMMAND_TARGETS" && !slices.Contains(items(turn.page["serverIds"]), any(id)) {
				return nil, invalid
			}
		}
		if _, err = q.sshTargets(ids); err != nil {
			return nil, err
		}
	}
	var graph agentFlow
	start := graph.add("START", field(args, "name"))
	config := object{}
	if len(ids) > 0 {
		config["execution"] = object{"serverIds": ids}
	}
	start["start"] = config
	if args["condition"] != nil {
		if err = graph.planCondition(obj(args["condition"])); err != nil {
			return nil, err
		}
	}
	for i, raw := range items(args["steps"]) {
		s := obj(raw)
		if !known(s, "name", "command", "timeout", "failurePolicy") || !draftName(s) || s["timeout"] != nil && !inRange(s["timeout"], 1, 3600, true) {
			return nil, draftInputHint("每个运维步骤需要 name 和 command。name 为 1 到 100 字，可选的 timeout 是 1 到 3600 的整数秒。不要添加未声明字段。")
		}
		if err = checkDraftCommand(s, "command", fmt.Sprintf("steps[%d].", i)); err != nil {
			return nil, err
		}
		shell := object{"command": s["command"]}
		if s["timeout"] != nil {
			shell["timeout"] = s["timeout"]
		}
		if p, specified := s["failurePolicy"]; specified {
			if !extended || p != "STOP" && p != "CONTINUE" {
				return nil, draftInputHint("请省略未知的失败策略，默认遇错即停。")
			}
			if p == "CONTINUE" {
				if !turn.planContinueRequested() {
					return nil, draftInputHint("用户未明确要求失败后继续，请保留默认的遇错停止策略。")
				}
				shell["continueOnFailure"] = true
			}
		}
		graph.add("SHELL", field(s, "name"))["shell"] = shell
	}
	graph.add("END", "完成")["finish"] = object{"workspaceRetention": "KEEP_ON_FAILURE"}
	canvas, err := graph.canvas()
	if err != nil {
		return nil, err
	}
	draft := object{"name": args["name"], "category": "CUSTOM", "description": field(args, "description"), "osRequirements": field(args, "osRequirements"), "canvas": canvas, "entryStartId": start["id"]}
	flow, err := selectedPlanFlow(draft)
	if err != nil {
		return nil, draftInputHint("方案未通过画布检查。请核对节点名、命令和条件值，移除凭据或不受支持的字段。")
	}
	if _, err = canvasCommands(flow, nil); err != nil {
		return nil, draftInputHint("运维方案需要可执行的命令节点。仅支持按目标系统或包管理器选择互斥路径。")
	}
	return object{"type": "OPERATION_PLAN", "draftOnly": true, "definition": draft}, nil
}
