package control

import (
	"slices"
	"strings"
)

// Only a selected template is mandatory. If the recommended shape cannot
// express the supplied steps, keep the native draft and surface the gap.
func (turn *chatTurn) prepareDraftTemplate(q *request, args object, scopes map[string]proposalScope) (object, error) {
	if turn.text == "" {
		if args["templateId"] != nil {
			return nil, prepareFlowTemplate(args)
		}
		return nil, nil
	}
	if err := turn.selectedTemplate(args); err != nil {
		return nil, err
	}
	if retry := draftFillGaps.FindStringSubmatch(turn.text); retry != nil && turn.draftRepair == nil {
		prev, err := turn.editableDraft(q, retry[1], scopes)
		if err != nil {
			return nil, err
		}
		plan := nextDraftRepair(prev)
		if plan == nil {
			return nil, draftInputHint("当前没有可自动补齐的字段，请使用局部修改或先确认资源。")
		}
		if err = plan.patch(args); err != nil {
			return nil, err
		}
		turn.previousDraft = prev
		turn.draftRepair = plan
	}
	edit := draftEdit.FindStringSubmatch(turn.text)
	if edit != nil {
		prev, err := turn.editableDraft(q, edit[1], scopes)
		if err != nil {
			return nil, err
		}
		turn.previousDraft = prev
		if err = patchDraftField(args, prev, edit[2], edit[3]); err != nil {
			return nil, err
		}
	}
	id := field(args, "templateId")
	selected := args["templateId"] != nil
	advice := object{"name": "原生执行链", "reason": "保留自定义步骤与依赖。"}
	if edit != nil {
		advice["changed"] = edit[2]
	} else if turn.draftRepair == nil {
		if err := turn.fillDraftResources(q, args, advice, scopes); err != nil {
			return nil, err
		}
	}
	if !selected {
		switch {
		case len(items(args["downstream"])) > 1:
			id = "SPLIT_DEPLOY"
		case len(items(args["downstream"])) == 1:
			id = "BUILD_DISTRIBUTE"
		case slices.ContainsFunc(items(args["triggers"]), func(v any) bool { return at(v, "kind") == "UPSTREAM" }):
			id = "FROM_UPSTREAM"
		case requiresHistoryInput(turn.text) || strings.Contains(turn.text, "回滚"):
			id = "HISTORY_DEPLOY"
		case len(items(args["parallel"])) > 1 && args["deployCommand"] != nil:
			id = "PARALLEL_DEPLOY"
		case args["buildCommand"] != nil || args["dockerfilePath"] != nil || len(items(args["parallel"])) > 1:
			id = "BUILD_ONLY"
			if args["deployCommand"] != nil {
				id = "BUILD_DEPLOY"
			}
		}
	}
	if id != "" || selected {
		input, _ := parseObject(encode(args))
		input["templateId"] = id
		if err := prepareFlowTemplate(input); err != nil {
			if selected {
				if err == errTemplateNeedsProducer && len(items(input["triggers"])) == 0 {
					return nil, turn.missingProducerHint(errTemplateNeedsProducer)
				}
				return nil, err
			}
			advice["reason"] = "保留原生步骤，推荐模板需要补充配置。" + err.Error()
		} else {
			clear(args)
			for k, v := range input {
				args[k] = v
			}
			for _, spec := range flowTemplateCatalog() {
				if spec["id"] == id {
					advice["id"], advice["name"], advice["reason"] = id, spec["name"], spec["description"]
					break
				}
			}
		}
	}
	return advice, nil
}

func rememberDraftParameters(advice, args, def object, servers []string) {
	params, _ := parseObject(encode(args))
	params["serverIds"] = servers
	if len(servers) == 0 {
		params["serverIds"] = []string{}
		advice["runtimeTarget"] = true
	}
	if sources := items(at(findObject(items(at(def, "canvas", "nodes")), "id", field(def, "startId")), "start", "sources")); len(sources) > 0 {
		if ref := at(sources[0], "ref"); ref != nil {
			params["ref"] = ref
		}
		for i, src := range sources[1:] {
			if refs := items(params["additionalSources"]); i < len(refs) && at(src, "ref") != nil {
				obj(refs[i])["ref"] = at(src, "ref")
			}
		}
	}
	for _, raw := range items(params["additionalSources"]) {
		delete(obj(raw), "id")
	}
	if len(encode(params)) <= 48000 {
		advice["parameters"] = params
	}
}
