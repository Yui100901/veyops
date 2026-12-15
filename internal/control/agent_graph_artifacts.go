package control

import (
	"slices"

	"github.com/google/uuid"
)

type draftArtifacts struct {
	proposed, inputs, outputs []object
	bySlug                    map[string]string
}

func (a *draftArtifacts) collect(args object, g graphGrant, outputs []string, builds draftBuilds) error {
	a.bySlug = map[string]string{}
	a.proposed, a.inputs, a.outputs = []object{}, []object{}, []object{}
	for _, v := range items(args["artifactInputs"]) {
		a.inputs = append(a.inputs, obj(v))
	}
	for _, raw := range items(args["newArtifacts"]) {
		o := obj(raw)
		if !known(o, "name", "slug", "kind", "relativePath", "source") || o["source"] != nil && o["source"] != "CURRENT" && o["source"] != "RUN_PARAMETER" {
			return draftInputHint("newArtifacts 仅支持 name、slug、kind、可选的 relativePath 及 source（CURRENT 或 RUN_PARAMETER）。")
		}
		spec, err := definitionFields(o)
		if err != nil {
			return draftInputHint("请核对 newArtifacts 的 name、slug、kind。FILE 和 DIRECTORY 使用工作区相对路径，DOCKER_IMAGE 的 slug 为不带标签的镜像仓库名且必须省略 relativePath。")
		}
		if g.slugs[spec.slug] {
			return draftInputHint("newArtifacts 的 slug 与本次选择或新增的产物重复，请仅登记一次。")
		}
		id := uuid.NewString()
		entry := object{"id": id, "name": spec.name, "slug": spec.slug, "kind": spec.kind}
		if spec.relative != nil {
			entry["relativePath"] = spec.relative
		}
		g.slugs[spec.slug], g.kinds[id], g.names[id] = true, spec.kind, spec.slug
		if o["source"] == "RUN_PARAMETER" {
			entry["source"] = "RUN_PARAMETER"
			a.inputs = append(a.inputs, object{"artifactDefinitionId": id, "source": "RUN_PARAMETER"})
		} else {
			outputs = append(outputs, id)
		}
		a.proposed = append(a.proposed, entry)
	}
	used := map[string]bool{}
	images := 0
	for _, id := range outputs {
		record := object{"artifactDefinitionId": id}
		slug := g.names[id]
		if g.kinds[id] == "DOCKER_IMAGE" {
			images++
			if node := builds.images[slug]; node != "" {
				record["buildNodeId"] = node
				used[slug] = true
			} else if node := builds.images[""]; node != "" {
				record["buildNodeId"] = node
			}
		}
		a.bySlug[slug] = id
		a.outputs = append(a.outputs, record)
		if args["deployCommand"] != nil && !slices.ContainsFunc(a.inputs, func(v object) bool { return v["artifactDefinitionId"] == id }) {
			a.inputs = append(a.inputs, object{"artifactDefinitionId": id, "source": "CURRENT"})
		}
	}
	for slug := range builds.images {
		if slug != "" && !used[slug] || slug == "" && images > 1 {
			return draftInputHint("每个 Dockerfile 的 imageSlug 应与本次登记的一个镜像产物 slug 对应。")
		}
	}
	if len(a.inputs) > 20 {
		return draftInputHint("包括自动引用的本次产物在内，每个入口最多引用 20 项。")
	}
	return nil
}

func (a *draftArtifacts) downstream(canvas object, raw []any, service string, base int) ([]object, error) {
	rules := []object{}
	for i, x := range raw {
		child := obj(x)
		config := object{}
		if ids := items(child["serverIds"]); len(ids) > 0 {
			config["execution"] = object{"serverIds": ids}
		}
		if svc := firstValue(child["serviceId"], service); svc != "" && svc != nil {
			config["release"] = object{"serviceId": svc}
		}
		inputs := []object{}
		seen := map[string]bool{}
		for _, s := range items(child["artifactSlugs"]) {
			slug, _ := s.(string)
			id := a.bySlug[slug]
			if id == "" || seen[id] {
				return nil, draftInputHint("下游 artifactSlugs 仅可使用主入口登记的产物标识，不能填 UUID 或重复值。")
			}
			inputs = append(inputs, object{"artifactDefinitionId": id, "source": "UPSTREAM"})
			seen[id] = true
		}
		config["artifacts"] = inputs
		g := agentFlow{row: base + i}
		start := g.add("START", field(child, "name"))
		start["start"] = config
		g.add("SHELL", "部署命令")["shell"] = object{"command": child["deployCommand"]}
		g.add("END", "完成")["finish"] = object{"workspaceRetention": "KEEP_ON_FAILURE"}
		added, err := g.canvas()
		if err != nil {
			return nil, err
		}
		for _, k := range []string{"nodes", "edges", "endpoints"} {
			canvas[k] = append(items(canvas[k]), items(added[k])...)
		}
		rules = append(rules, object{"kind": "UPSTREAM", "name": "上游构建成功", "upstreamFlowId": at(items(canvas["endpoints"])[0], "startId"), "upstreamStatus": "SUCCESS", "flowId": start["id"], "enabled": false})
	}
	return rules, nil
}

// Run the same checks used at adoption, including unsaved definitions. The
// grant has already validated the identities of existing services and versions.
func (g graphGrant) validateDraft(compiled, binding object, a draftArtifacts) error {
	index := g.resources
	for _, entry := range a.proposed {
		entryID := field(entry, "id")
		index["ARTIFACT_DEFINITION"][entryID] = object{"slug": entry["slug"], "kind": entry["kind"], "relative_path": entry["relativePath"]}
	}
	for _, version := range items(binding["fixedArtifacts"]) {
		index["ARTIFACT"][field(obj(version), "artifactId")] = object{"artifact_definition_id": at(version, "artifactDefinitionId")}
	}
	for _, raw := range items(compiled["flows"]) {
		flow := obj(raw)
		start := findObject(items(flow["nodes"]), "type", "START")
		if id := field(obj(at(start, "start", "release")), "serviceId"); id != "" {
			index["SERVICE"][id] = object{"id": id}
		}
		if len(index.checkFlowDirectories(flow)) > 0 {
			return draftInputHint("仓库的检出目录不可用或重名。请核对各仓库 checkoutDirectory，不要覆盖同一目录。")
		}
		if issue := index.checkFlowArtifacts(flow, start); issue != nil {
			return draftInputHint("产物校验未通过。请核对产物路径、环境变量是否重名，以及每个消费入口的 serviceId 是否在对应定义的 serviceIds 范围内。")
		}
	}
	return nil
}
