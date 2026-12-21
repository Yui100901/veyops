package control

import (
	"slices"
	"strings"
)

// The catalog describes parameter choices, not stored graphs. Both the
// editor and the assistant expand them through the native graph builder.
func flowTemplateCatalog() []object {
	spec := func(id, name, description, required, optional, conflicts string, entries ...string) object {
		paths := []object{}
		for _, entry := range entries {
			steps := strings.Split(entry, " → ")
			paths = append(paths, object{"name": steps[0], "steps": steps})
		}
		defaults := object{"serverIds": []string{}, "triggers": []string{}}
		if id == "HISTORY_DEPLOY" {
			defaults["source"] = "RUN_PARAMETER"
		}
		if id == "FROM_UPSTREAM" || id == "BUILD_DISTRIBUTE" || id == "SPLIT_DEPLOY" {
			defaults["upstreamStatus"], defaults["enabled"] = "SUCCESS", false
		}
		manual := strings.Fields("name " + required)
		for i, entry := range manual {
			manual[i] = strings.TrimSuffix(entry, "|newArtifacts")
		}
		if id == "FROM_UPSTREAM" || id == "BUILD_DISTRIBUTE" || id == "SPLIT_DEPLOY" {
			manual = append(manual, "serverIds")
			if id == "FROM_UPSTREAM" {
				manual = append(manual, "triggers[].upstreamFlowId")
			} else {
				manual = append(manual, "downstream[].serverIds")
			}
		}
		return object{
			"id": id, "name": name, "description": description, "entries": paths,
			"artifactTypes": []string{"DIRECTORY", "FILE", "DOCKER_IMAGE"},
			"required":      strings.Fields("name " + required), "manualRequired": manual, "optional": strings.Fields("serverIds environmentSetIds " + optional),
			"defaults": defaults, "conflicts": strings.Fields(conflicts),
		}
	}
	const buildOptions = "repositoryId ref additionalSources installCommand steps parallel triggers"
	const deployConflicts = "repositoryId additionalSources buildCommand installCommand dockerfilePath artifactIds parallel downstream"
	return []object{
		spec("BUILD_DEPLOY", "构建并部署", "同一入口完成构建和部署，可登记本次产物。", "buildCommand|dockerfilePath|parallel|steps deployCommand", buildOptions+" artifactIds serviceId", "downstream", "构建并部署 → 构建 → 部署"),
		spec("BUILD_ONLY", "仅构建登记", "手动或按独立触发规则构建，登记产物供其他入口使用。", "buildCommand|dockerfilePath|parallel|steps", buildOptions+" artifactIds", "deployCommand downstream", "仅构建 → 构建 → 登记"),
		spec("HISTORY_DEPLOY", "仅部署或历史回滚", "手动选择历史版本，无源码检出和重建。", "artifactInputs|newArtifacts deployCommand", "serviceId steps", deployConflicts+" triggers", "历史部署 → 选择版本 → 部署"),
		spec("PARALLEL_DEPLOY", "并行构建后部署", "各分支独立构建，全部汇合并检查通过后部署。", "parallel steps deployCommand", "repositoryId ref additionalSources artifactIds serviceId triggers", "condition downstream", "并行构建 → 汇合 → 检查 → 部署"),
		spec("BUILD_DISTRIBUTE", "构建成功后自动部署", "一次构建成功后触发一个部署入口，可多选目标。", "buildCommand|dockerfilePath|parallel|steps artifactIds|newArtifacts downstream", buildOptions, "deployCommand", "仅构建 → 构建 → 登记", "成功触发 → 使用上游产物 → 部署"),
		spec("FROM_UPSTREAM", "使用已有上游部署", "只追加下游，绑定已选草稿入口的成功事件和产物。", "artifactInputs triggers deployCommand", "serviceId steps", deployConflicts, "已有上游成功 → 使用上游产物 → 部署"),
		spec("SPLIT_DEPLOY", "一次构建，分路部署", "一次构建成功后分别触发 2 至 6 路部署，各自选择产物和目标。", "buildCommand|dockerfilePath|parallel|steps artifactIds|newArtifacts downstream", buildOptions, "deployCommand", "仅构建 → 构建 → 登记", "成功触发 → 部署第 1 路", "成功触发 → 部署其余各路"),
	}
}

const errTemplateNeedsProducer draftInputHint = "使用已有上游需要一条 UPSTREAM 成功触发规则。"

// Keep missing or incompatible choices visible instead of dropping a
// supplied command, silently widening the trigger or changing the source.
func prepareFlowTemplate(args object) error {
	id := field(args, "templateId")
	var spec object
	for _, s := range flowTemplateCatalog() {
		if s["id"] == id {
			spec = s
			break
		}
	}
	if spec == nil {
		return draftInputHint("templateId 需要有效的可配置内置模板。")
	}
	for _, key := range spec["conflicts"].([]string) {
		if v, ok := args[key]; ok && (items(v) == nil || len(items(v)) != 0) {
			return draftInputHint(field(spec, "name") + " 与参数 " + key + " 冲突，请核对所选模板。")
		}
	}
	hasStep := func(steps []any, kind string) bool {
		return slices.ContainsFunc(steps, func(v any) bool { return at(v, "kind") == kind })
	}
	steps, branches := items(args["steps"]), items(args["parallel"])
	build := args["buildCommand"] != nil || args["dockerfilePath"] != nil || hasStep(steps, "BUILD")
	for _, branch := range branches {
		build = build || hasStep(items(at(branch, "steps")), "BUILD")
	}
	if id == "HISTORY_DEPLOY" || id == "FROM_UPSTREAM" {
		if build || args["sourceReview"] == true || args["sourceDotenv"] == true {
			return draftInputHint("部署入口不能检出或重新构建，请核对 steps 和源码配置。")
		}
		inputs, proposed := items(args["artifactInputs"]), items(args["newArtifacts"])
		if len(inputs)+len(proposed) == 0 {
			return draftInputHint("部署模板须通过 artifactInputs 选择产物定义及版本来源。")
		}
		for _, raw := range inputs {
			input := obj(raw)
			if id == "FROM_UPSTREAM" {
				if input["source"] != "UPSTREAM" {
					return draftInputHint("已有上游部署只接受 UPSTREAM 产物输入。")
				}
			} else if input["source"] == nil && input != nil {
				input["source"] = "RUN_PARAMETER"
			} else if input["source"] != "RUN_PARAMETER" && input["source"] != "FIXED" {
				return draftInputHint("历史部署须选择 RUN_PARAMETER 或 FIXED 产物版本。")
			}
		}
		for _, raw := range proposed {
			if id == "FROM_UPSTREAM" || at(raw, "source") != "RUN_PARAMETER" {
				return draftInputHint("仅手动历史部署可新增待选定义，请设置 newArtifacts.source=RUN_PARAMETER。")
			}
		}
		if id == "FROM_UPSTREAM" {
			rules := items(args["triggers"])
			if len(rules) != 1 || at(rules[0], "kind") != "UPSTREAM" {
				return errTemplateNeedsProducer
			}
			rule := obj(rules[0])
			if rule["upstreamStatus"] != nil && rule["upstreamStatus"] != "SUCCESS" {
				return draftInputHint("上游产物只能在 SUCCESS 时传递。")
			}
			rule["upstreamStatus"] = "SUCCESS"
		}
	} else if !build {
		return draftInputHint("缺少构建，请填写 buildCommand、dockerfilePath 或原生 BUILD 步骤。")
	}
	switch id {
	case "BUILD_DISTRIBUTE", "SPLIT_DEPLOY":
		if len(items(args["serverIds"])) > 1 {
			return draftInputHint("本次只构建一次，请在 serverIds 中选择一台构建服务器。")
		}
		children := len(items(args["downstream"]))
		if (id == "BUILD_DISTRIBUTE" && children != 1) || (id == "SPLIT_DEPLOY" && (children < 2 || children > 6)) {
			return draftInputHint("downstream 数量与模板不匹配。自动部署需要 1 路，分路部署需要 2 至 6 路。")
		}
		if len(items(args["artifactIds"]))+len(items(args["newArtifacts"])) == 0 {
			return draftInputHint("请用 artifactIds 或 newArtifacts 登记本次分发的产物。")
		}
	case "BUILD_ONLY":
	default:
		if args["deployCommand"] == nil {
			return draftInputHint("部署模板缺少 deployCommand。")
		}
	}
	if id == "PARALLEL_DEPLOY" && (len(branches) < 2 || !hasStep(steps, "CHECK") || slices.ContainsFunc(branches, func(v any) bool { return !hasStep(items(at(v, "steps")), "BUILD") })) {
		return draftInputHint("parallel 需要至少两路 BUILD 分支，并在汇合后的 steps 中配置 CHECK。")
	}
	delete(args, "templateId")
	return nil
}
