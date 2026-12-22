package control

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/flowsteps"
	"github.com/Yui100901/veyops/internal/graphdraft"
)

func resolveRunParameters(in graphStart, config, env object) error {
	defs, err := graphdraft.ReadRunParameters(config)
	if err != nil {
		return reject(400, err.Error())
	}
	params := obj(in.inputs["parameters"])
	allowed := map[string]bool{}
	variables := obj(env["variables"])
	sources := items(env["variableSources"])
	result := []any{}
	for _, def := range defs {
		key, id := def.Key, "input:"+def.Key
		allowed[id] = true
		issue := func(msg string) error {
			msg = fmt.Sprintf("运行参数 %s · %s", key, msg)
			return &problem{status: 400, message: msg, planIssue: object{"code": "INPUT", "message": msg, "parameterId": id, "nodeId": in.flowID, "flowId": in.flowID}}
		}
		if at(env, "secretVariables", key) != nil {
			return issue("不能覆盖敏感变量")
		}
		existing, exists := variables[key]
		if exists != def.UseVariable {
			return issue("请明确选择已声明的普通变量，或改用新变量名")
		}
		v, provided := params[id]
		origin := "INPUT"
		if !provided {
			v, origin = def.Default, "DEFAULT"
			if def.UseVariable {
				v, origin = existing, "VARIABLE"
				if def.Kind == "NUMBER" {
					if num, valid := flowsteps.Literal("NUMBER", field(variables, key)); valid {
						v = num
					}
				}
				if def.Kind == "BOOLEAN" && (v == "true" || v == "false") {
					v = v == "true"
				}
			}
		} else if in.triggerType != "" {
			origin = "MAPPING"
		}
		receipt := object{"key": key, "kind": def.Kind, "source": origin}
		if v == nil {
			if def.Required {
				return issue("请填写必填参数或配置默认值")
			}
			receipt["source"] = "OMITTED"
		} else {
			if !def.Valid(v) || redactLogText(fmt.Sprint(v), nil) != fmt.Sprint(v) || secretAssignment.MatchString(fmt.Sprint(v)) {
				return issue("值无效，请核对类型、长度、选项或敏感内容")
			}
			receipt["value"] = v
			variables[key] = fmt.Sprint(v)
			source := object{"key": key, "source": "INPUT", "isSecret": false}
			if old := findObject(sources, "key", key); old != nil {
				source["overriddenSources"] = append(slices.Clone(items(old["overriddenSources"])), old["source"])
				maps.Copy(old, source)
			} else {
				sources = append(sources, source)
			}
		}
		result = append(result, receipt)
	}
	for k := range params {
		if strings.HasPrefix(k, "input:") && !allowed[k] {
			return reject(400, "运行参数未由当前入口声明")
		}
	}
	if len(result) > 0 {
		env["runtimeInputs"] = result
		env["variableSources"] = sources
	}
	return nil
}

func ensureInputSources(env object) error {
	for _, raw := range items(env["runtimeInputs"]) {
		e := obj(raw)
		if key := field(e, "key"); e["source"] != "OMITTED" && (at(env, "variables", key) != fmt.Sprint(e["value"]) || at(findObject(items(env["variableSources"]), "key", key), "isSecret") == true) {
			return reject(400, "运行参数与敏感变量或仓库文件冲突")
		}
	}
	return nil
}
