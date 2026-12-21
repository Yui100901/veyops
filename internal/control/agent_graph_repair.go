package control

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// Keep the first, already valid receipt. One more existing tool round may
// supply a patch for missing fields only. It cannot call any other tool,
// select another project or change an unrelated command.
type draftRepairPlan struct {
	base         object
	checks       []draftCheck
	fields       []string
	childTargets bool
	childChecks  bool
}

func nextDraftRepair(receipt object) *draftRepairPlan {
	p := &draftRepairPlan{base: obj(at(receipt, "definition", "templateAdvice", "parameters"))}
	if p.base == nil || at(receipt, "definition", "templateAdvice", "changed") != nil || json.Unmarshal([]byte(encode(at(receipt, "definition", "requirements"))), &p.checks) != nil {
		return nil
	}
	add := func(keys ...string) {
		for _, key := range keys {
			if !slices.Contains(p.fields, key) {
				p.fields = append(p.fields, key)
			}
		}
	}
	for _, c := range p.checks {
		if c.Status != "MISSING" {
			continue
		}
		switch c.Kind {
		case "SERVERS":
			if c.Scope == "部署入口" && len(items(p.base["downstream"])) > 0 {
				p.childTargets = true
				add("downstream")
			} else {
				add("serverIds")
			}
		case "repositories":
			add("repositoryId", "additionalSources")
		case "BRANCH":
			add("ref")
		case "services":
			add("serviceId")
		case "environmentSets":
			add("environmentSetIds")
		case "POLL", "PUSH", "TIMER", "TAG", "PRODUCER":
			add("triggers")
		case "UPSTREAM_SUCCESS":
			if c.Match == "SUCCESS" {
				add("triggers")
			} else if len(items(p.base["downstream"])) == 0 {
				if len(items(p.base["artifactInputs"])) > 0 {
					add("triggers", "artifactInputs")
				} else {
					add("downstream")
				}
			}
		case "ARTIFACT_KIND", "HISTORY", "FIXED", "artifacts", "OUTPUTS":
			add("artifactIds", "artifactInputs", "newArtifacts")
		case "PARALLEL_JOIN":
			add("parallel")
		case "CHECK_BEFORE_BUILD":
			add("preBuildChecks")
		case "CHECK_AFTER_DEPLOY":
			if p.base["deployCommand"] != nil {
				add("postDeployChecks")
			}
			for _, child := range items(p.base["downstream"]) {
				if len(items(at(child, "postDeployChecks"))) == 0 {
					p.childChecks = true
					add("downstream")
					break
				}
			}
		case "CHECK_BEFORE_DEPLOY":
			add("steps")
		}
	}
	if len(p.fields) == 0 {
		return nil
	}
	return p
}

func (p *draftRepairPlan) patch(args object) error {
	if args["projectId"] != p.base["projectId"] {
		return draftInputHint("只能修正当前项目的候选。")
	}
	for _, key := range p.fields {
		value, sent := args[key]
		if !sent || value == nil {
			continue
		}
		if key == "downstream" && (p.childTargets || p.childChecks) {
			children := items(p.base[key])
			if len(children) != len(items(value)) {
				return draftInputHint("修正时须保留下游数量。")
			}
			for i, v := range items(value) {
				child := obj(children[i])
				if name := at(v, "name"); p.childChecks && name != nil && name != child["name"] {
					return draftInputHint("修正时须保留下游顺序和名称。")
				}
				if p.childTargets && at(v, "serverIds") != nil {
					child["serverIds"] = at(v, "serverIds")
				}
				if p.childChecks && len(items(child["postDeployChecks"])) == 0 && at(v, "postDeployChecks") != nil {
					child["postDeployChecks"] = at(v, "postDeployChecks")
				}
			}
			continue
		}
		if key == "triggers" || key == "artifactInputs" || key == "artifactIds" || key == "newArtifacts" || key == "steps" || key == "preBuildChecks" || key == "postDeployChecks" || key == "additionalSources" || key == "environmentSetIds" {
			for _, old := range items(p.base[key]) {
				if !slices.ContainsFunc(items(value), func(v any) bool { return encode(old) == encode(v) }) {
					return draftInputHint("请保留已核对的配置，只补充缺失项。")
				}
			}
		}
		p.base[key] = value
	}
	clear(args)
	maps.Copy(args, p.base)
	return nil
}

func (p *draftRepairPlan) improved(after []draftCheck) bool {
	gain := false
	for _, old := range p.checks {
		if old.Origin != "USER" {
			continue
		}
		index := slices.IndexFunc(after, func(c draftCheck) bool {
			return c.Kind == old.Kind && c.Scope == old.Scope && c.Match == old.Match && slices.Equal(c.IDs, old.IDs)
		})
		if index == -1 || old.Status == "SATISFIED" && after[index].Status != "SATISFIED" {
			return false
		}
		gain = gain || old.Status == "MISSING" && after[index].Status == "SATISFIED"
	}
	return gain
}

func (p *draftRepairPlan) instruction() string {
	downstream := ""
	if p.childChecks {
		downstream = "保持 downstream 原顺序和数量，为缺少后置检查的下游补充 postDeployChecks。"
	}
	return "已保存原候选。只根据已核实的项目资料修正 requirements 中的 MISSING。在同一项目提交一次 draft_execution_graph，仅可补充 " + strings.Join(p.fields, "、") + "，数组要保留原有项。" + downstream + "不改其他参数。证据不足则说明缺项并停止。"
}

func draftReviewSummary(receipt object) string {
	var missing []string
	verification := false
	for _, v := range items(at(receipt, "definition", "requirements")) {
		if at(v, "status") == "UNVERIFIED" && at(v, "kind") == "SCRIPT" {
			verification = true
			continue
		}
		if at(v, "status") != "SATISFIED" {
			missing = append(missing, field(obj(v), "scope")+" · "+field(obj(v), "label"))
		}
	}
	if len(missing) > 0 {
		return "草稿仍有未满足或待确认的条件，包括" + strings.Join(missing, "、") + "。请核对差异后再采用，脚本尚未执行。"
	}
	if verification {
		return "结构核验完成，脚本实际行为仍待验证。草稿尚未发布或执行。"
	}
	return ""
}
