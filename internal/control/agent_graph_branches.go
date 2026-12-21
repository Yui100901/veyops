package control

import (
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

func optionalDraftList(args object, key string, max int) bool {
	raw, ok := args[key]
	return !ok || items(raw) != nil && len(items(raw)) <= max
}

func draftName(o object) bool {
	return stringField(o, "name", 1, 100, false) && strings.TrimSpace(field(o, "name")) != ""
}

// Parse only the outer command, without invoking a shell or evaluating expansions.
// Use a conservative cross-shell check: if either grammar accepts it we leave
// runtime compatibility to review. Parser errors can include private input.
func checkDraftShell(path, command string) error {
	_, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(command), "")
	if err == nil {
		return nil
	}
	_, err = syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err == nil {
		return nil
	}
	if e, ok := err.(syntax.ParseError); ok && e.Pos.Line() > 0 {
		path += fmt.Sprintf("（第 %d 行附近）", e.Pos.Line())
	}
	return draftInputHint(path + " 的 Shell 语法有误。请检查引号、条件和分隔符。命令组末尾在 } 前加分号或换行。请修正后重新提交完整草稿。")
}

func checkDraftCommand(o object, key, prefix string) error {
	v := field(o, key)
	if !stringField(o, key, 1, 65536, false) || strings.TrimSpace(v) == "" {
		return draftInputHint(key + " 须为 1 到 65536 个字符的非空字符串，不使用时请省略。")
	}
	if privateCommandText.MatchString(v) || secretAssignment.MatchString(v) {
		return draftInputHint(key + " 不能包含凭据或凭据赋值，请使用预先配置的环境变量。")
	}
	if key == "dockerfilePath" {
		return nil
	}
	if startsWithPipefail(v) {
		return draftInputHint("节点由 /bin/sh -c 执行，目标可能不支持 pipefail。请改用 set -eu 并分步检查管道各阶段，确需 Bash 时先验证可用再显式调用。")
	}
	return checkDraftShell(prefix+key, v)
}

// Map each Dockerfile to its own registration even when several builds finish
// in parallel. Never infer the producing node by node order.
type draftBuilds struct {
	directory string
	images    map[string]string
}

func (b *draftBuilds) build(g *agentFlow, name string, config object, slug string) error {
	if config["repoPath"] == nil && b.directory != "" {
		config["repoPath"] = b.directory
	}
	n := g.add("BUILD", name)
	n["build"] = config
	if config["dockerfilePath"] != nil {
		if b.images[slug] != "" || slug == "" && len(b.images) != 0 || b.images[""] != "" {
			return draftInputHint("多个 Dockerfile 构建必须分别填写不同的 imageSlug，且与本次镜像产物标识一致。")
		}
		b.images[slug] = field(n, "id")
	} else if slug != "" {
		return draftInputHint("imageSlug 只能与 dockerfilePath 一起填写。")
	}
	return nil
}

func (b *draftBuilds) steps(g *agentFlow, raw []any, prefix string) error {
	for i, v := range raw {
		x := obj(v)
		if !known(x, "name", "kind", "command", "directory", "dockerfilePath", "imageSlug") || !draftName(x) || !stringField(x, "directory", 0, 300, true) || !stringField(x, "imageSlug", 1, 255, true) {
			return draftInputHint("steps 每项须有名称、kind 和命令，可指定工作区相对目录 directory。")
		}
		path := fmt.Sprintf("%ssteps[%d].", prefix, i)
		if x["kind"] != "BUILD" || x["dockerfilePath"] == nil || x["command"] != nil {
			if err := checkDraftCommand(x, "command", path); err != nil {
				return err
			}
		}
		switch x["kind"] {
		case "SHELL", "CHECK":
			if x["dockerfilePath"] != nil || x["imageSlug"] != nil {
				return draftInputHint("只有 BUILD 步骤支持 Dockerfile。")
			}
			g.add(field(x, "kind"), field(x, "name"))["shell"] = selectFields(x, "command", "directory")
		case "BUILD":
			config := object{}
			if x["command"] != nil {
				config["buildCommand"] = x["command"]
			}
			if x["directory"] != nil {
				config["repoPath"] = x["directory"]
			}
			if x["dockerfilePath"] != nil {
				if err := checkDraftCommand(x, "dockerfilePath", path); err != nil {
					return err
				}
				config["dockerfilePath"] = x["dockerfilePath"]
			}
			if err := b.build(g, field(x, "name"), config, field(x, "imageSlug")); err != nil {
				return err
			}
		default:
			return draftInputHint("steps.kind 仅支持 BUILD、SHELL 或 CHECK。")
		}
	}
	return nil
}

type draftLane struct {
	flow agentFlow
	when string
}

// Branches have no edges to their neighbours. Only the common split and join
// are shared. Layout depth follows the longest branch.
func (g *agentFlow) join(split object, lanes []draftLane) {
	for _, l := range lanes {
		g.column = max(g.column, l.flow.column)
		edge := object{"from": split["id"], "to": l.flow.nodes[0]["id"]}
		if l.when != "" {
			edge["when"] = l.when
		}
		g.nodes = append(g.nodes, l.flow.nodes...)
		g.edges = append(g.edges, edge)
		g.edges = append(g.edges, l.flow.edges...)
	}
	join := g.node("JOIN", "汇合")
	for _, l := range lanes {
		g.edges = append(g.edges, object{"from": l.flow.nodes[len(l.flow.nodes)-1]["id"], "to": join["id"]})
	}
}

func (b *draftBuilds) stages(g *agentFlow, args, config object) error {
	if !optionalDraftList(args, "steps", 20) || !optionalDraftList(args, "parallel", 8) {
		return draftInputHint("steps 最多 20 项，parallel 须为 2 到 8 路分支。")
	}
	if raw := items(args["parallel"]); len(raw) > 0 {
		if len(raw) < 2 || args["condition"] != nil {
			return draftInputHint("parallel 至少两路，不能与 condition 同时指定。")
		}
		split := g.add("PARALLEL", "并行执行")
		var lanes []draftLane
		for i, v := range raw {
			x := obj(v)
			if !known(x, "name", "steps") || !draftName(x) || len(items(x["steps"])) < 1 || len(items(x["steps"])) > 8 {
				return draftInputHint("每条并行分支须有 name 和 1 至 8 个 steps。")
			}
			lane := draftLane{flow: agentFlow{column: g.column, row: i}}
			if err := b.steps(&lane.flow, items(x["steps"]), fmt.Sprintf("parallel[%d].", i)); err != nil {
				return err
			}
			first := lane.flow.nodes[0]
			if title := field(x, "name") + " · " + field(first, "name"); len([]rune(title)) <= 100 && x["name"] != first["name"] {
				first["name"] = title
			}
			lanes = append(lanes, lane)
		}
		g.join(split, lanes)
	}
	if args["condition"] != nil {
		if err := g.routeByVariable(obj(args["condition"]), config); err != nil {
			return err
		}
	}
	return b.steps(g, items(args["steps"]), "")
}

func (g *agentFlow) routeByVariable(condition, config object) error {
	invalid := draftInputHint("condition 需要普通变量 parameterKey、defaultValue、1 至 10 个不同的 cases 和 fallback，各路径都要有 name、command。")
	cases := items(condition["cases"])
	if !known(condition, "parameterKey", "defaultValue", "cases", "fallback") || !stringField(condition, "parameterKey", 1, 64, false) || !stringField(condition, "defaultValue", 1, 500, false) || len(cases) < 1 || len(cases) > 10 {
		return invalid
	}
	key := field(condition, "parameterKey")
	config["environmentEntries"] = append(items(config["environmentEntries"]), object{"kind": "VARIABLE", "key": key, "value": condition["defaultValue"]})
	return g.decision(key, object{"parameterKey": key}, condition, invalid)
}

// The caller owns the selector. Only exclusive branches share a common join.
// Project flows use a declared variable, standalone plans use a target fact.
func (g *agentFlow) decision(name string, selector, condition object, invalid error) error {
	split := g.add("CONDITION", name)
	cases := items(condition["cases"])
	var lanes []draftLane
	var rules []object
	for i, v := range append(cases, condition["fallback"]) {
		c := obj(v)
		if !known(c, "name", "command", "value") || !draftName(c) {
			return invalid
		}
		path := "condition.fallback."
		if i < len(cases) {
			path = fmt.Sprintf("condition.cases[%d].", i)
		}
		if err := checkDraftCommand(c, "command", path); err != nil {
			return err
		}
		lane := draftLane{flow: agentFlow{column: g.column, row: i}, when: "DEFAULT"}
		if i < len(cases) {
			if !stringField(c, "value", 0, 500, false) {
				return invalid
			}
			id := fmt.Sprintf("case-%d", i+1)
			rules = append(rules, object{"id": id, "label": c["name"], "value": c["value"]})
			lane.when = "CASE:" + id
		} else if c["value"] != nil {
			return invalid
		}
		lane.flow.add("SHELL", field(c, "name"))["shell"] = object{"command": c["command"]}
		lanes = append(lanes, lane)
	}
	selector["cases"] = rules
	split["branch"] = selector
	g.join(split, lanes)
	return nil
}

// Place checks on the requested side of the build or deployment, keeping
// ordinary steps in their original order. Only the caller chooses the field.
func (g *agentFlow) checks(args object, key string) error {
	if !optionalDraftList(args, key, 20) {
		return draftInputHint(key + " 需要检查列表，最多 20 项。")
	}
	before := len(g.nodes)
	for i, raw := range items(args[key]) {
		if key == "postDeployChecks" && args["deployCommand"] == nil {
			return draftInputHint("独立的部署后检查需要同一入口的 deployCommand。")
		}
		step := obj(raw)
		if !known(step, "name", "command", "directory") || !draftName(step) || !stringField(step, "directory", 0, 300, true) {
			return draftInputHint(key + " 每项需要 name、command，可指定工作区相对目录 directory。")
		}
		if err := checkDraftCommand(step, "command", fmt.Sprintf("%s[%d].", key, i)); err != nil {
			return err
		}
		g.add("CHECK", field(step, "name"))["shell"] = selectFields(step, "command", "directory")
	}
	if key == "postDeployChecks" && before > 0 && len(g.nodes) > before && g.nodes[before-1]["operation"] == "SHELL" {
		start := obj(g.nodes[0]["start"])
		deployment := object{"writeNodeId": g.nodes[before-1]["id"], "verificationNodeId": g.nodes[len(g.nodes)-1]["id"]}
		if at(start, "release", "serviceId") == nil {
			deployment["scope"] = "project-default"
		}
		start["deployment"] = deployment
	}
	return nil
}
