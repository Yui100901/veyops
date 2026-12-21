package control

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Store both the independent criterion and its observed result in the tool
// receipt. On adoption, only the criterion is read back from the receipt.
// Neither rendering nor the caller can supply an acceptance flag.
type draftCheck struct {
	draftCriterion
	Origin   string   `json:"origin"`
	Status   string   `json:"status"`
	Detail   string   `json:"detail,omitempty"`
	Evidence []string `json:"evidence,omitempty"`
}

type draftReview struct {
	canvas      object
	rules       []object
	starts      []object
	nodes       map[string]object
	next        map[string][]string
	definitions map[string]object
	outputs     []any
	deployments []string
	commonRun   bool
}

func newDraftReview(canvas object, rules []object, defs map[string]object, binding object, deployments []string) draftReview {
	r := draftReview{canvas: canvas, rules: rules, definitions: defs, nodes: map[string]object{}, next: map[string][]string{}, commonRun: binding["sameBuild"] == true, deployments: deployments}
	for _, v := range items(canvas["nodes"]) {
		r.nodes[field(obj(v), "id")] = obj(v)
	}
	for _, v := range items(canvas["edges"]) {
		from := field(obj(v), "from")
		r.next[from] = append(r.next[from], field(obj(v), "to"))
	}
	for i, v := range items(canvas["endpoints"]) {
		r.starts = append(r.starts, r.nodes[field(obj(v), "startId")])
		if i == 0 {
			r.outputs = items(at(r.nodes[field(obj(v), "endId")], "finish", "artifacts"))
		}
	}
	return r
}

func (r draftReview) consumers() []object {
	if len(r.starts) > 1 {
		return r.starts[1:]
	}
	return r.starts
}

// Check reachability in the canvas, not drawing order, node names or text
// inside scripts. Blocking a node tests whether every path must pass it.
func (r draftReview) reaches(from, to, blocked string) bool {
	seen := map[string]bool{blocked: true}
	queue := []string{from}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if seen[n] {
			continue
		}
		seen[n] = true
		if n == to {
			return true
		}
		queue = append(queue, r.next[n]...)
	}
	return false
}

func (r draftReview) ordered(op string) []string {
	root := field(r.starts[0], "id")
	end := field(obj(items(r.canvas["endpoints"])[0]), "endId")
	// CONDITION is a node type, unlike the PARALLEL operation on a FUNCTION.
	key := "operation"
	if op == "CONDITION" {
		key = "type"
	}
	for _, v := range items(r.canvas["nodes"]) {
		id := field(obj(v), "id")
		if at(v, key) != op || !r.reaches(root, id, "") || !r.reaches(id, end, "") || r.reaches(root, end, id) {
			continue
		}
		if slices.ContainsFunc(r.deployments, func(d string) bool { return r.reaches(root, d, id) }) {
			continue
		}
		if op == "CHECK" || op == "BUILD" {
			if len(r.deployments) == 0 && len(r.starts) == 1 {
				continue
			}
			return []string{id}
		}
		for _, join := range items(r.canvas["nodes"]) {
			target := field(obj(join), "id")
			if at(join, "operation") != "JOIN" || len(r.next[id]) < 2 || r.reaches(root, end, target) || !r.reaches(target, end, "") {
				continue
			}
			if slices.ContainsFunc(r.next[id], func(branch string) bool { return branch == target || !r.reaches(branch, target, "") }) {
				continue
			}
			if !slices.ContainsFunc(r.deployments, func(d string) bool { return r.reaches(root, d, target) }) {
				return []string{id, target}
			}
		}
	}
	return nil
}

func (r draftReview) success(start object) bool {
	inputs := items(at(start, "start", "artifacts"))
	if len(inputs) == 0 {
		return false
	}
	for _, raw := range inputs {
		if at(raw, "source") != "UPSTREAM" || len(r.starts) > 1 && findObject(r.outputs, "artifactDefinitionId", field(obj(raw), "artifactDefinitionId")) == nil {
			return false
		}
	}
	return r.successTrigger(start)
}

func (r draftReview) successTrigger(start object) bool {
	found := false
	for _, rule := range r.rules {
		if rule["flowId"] != start["id"] {
			continue
		}
		producer := field(rule, "upstreamFlowId")
		if rule["kind"] != "UPSTREAM" || rule["upstreamStatus"] != "SUCCESS" ||
			producer == "" || producer == start["id"] || len(r.starts) > 1 && producer != r.starts[0]["id"] {
			return false
		}
		found = true
	}
	return found
}

func (r draftReview) artifacts(scope string) []any {
	if scope == "主入口" {
		return r.outputs
	}
	var inputs []any
	for _, s := range r.consumers() {
		for _, v := range items(at(s, "start", "artifacts")) {
			id := field(obj(v), "artifactDefinitionId")
			if findObject(inputs, "artifactDefinitionId", id) == nil {
				inputs = append(inputs, v)
			}
		}
	}
	return inputs
}

func (r draftReview) check(c draftCriterion) draftCheck {
	result := draftCheck{draftCriterion: c, Origin: "USER", Status: "MISSING", Detail: "当前草稿缺少对应配置，请修改后复核。"}
	if len(r.starts) == 0 {
		return result
	}
	root := r.starts[0]
	id := field(root, "id")
	scoped := r.starts[:1]
	if c.Scope == "部署入口" {
		scoped = r.consumers()
	}
	ok := func(ids ...string) draftCheck {
		result.Status, result.Evidence, result.Detail = "SATISFIED", ids, c.Context
		return result
	}
	pending := func(note string) draftCheck {
		result.Status, result.Detail = "PENDING", note
		return result
	}
	if len(c.IDs) == 0 && slices.Contains([]string{"SERVERS", "PRODUCER", "repositories", "services", "environmentSets", "artifacts"}, c.Kind) {
		return pending("无法唯一核实指定资源，请确认可见范围、名称和配置。")
	}
	if c.Kind == "UPSTREAM_IMAGE" || c.Kind == "NO_BUILD" || c.Kind == "HISTORY" || c.Kind == "SAME_RUN" || c.Kind == "FIXED" {
		for _, start := range scoped {
			for _, v := range items(r.canvas["nodes"]) {
				script, _ := at(v, "shell", "command").(string)
				if script == "" || !r.reaches(field(start, "id"), field(obj(v), "id"), "") {
					continue
				}
				if c.Kind == "NO_BUILD" && draftShellBuild.MatchString(script) || c.Kind != "NO_BUILD" && draftLiteralLatest.MatchString(script) {
					result.Status, result.Detail, result.Evidence = "UNVERIFIED", "脚本可能重新构建或使用 latest，请核对实际调用和所选版本。", []string{field(obj(v), "id")}
					return result
				}
			}
		}
	}
	switch c.Kind {
	case "ENVIRONMENT":
		return pending("环境名不能证明服务器归属，请在采用前核对部署位置。")
	case "BRANCH_ROUTE":
		if ids := r.routeEvidence(); len(ids) > 0 {
			result.Evidence = ids
			return pending("已有分流结构，请核对 Git 分支来源、各分支的去向及未匹配分支是否停止。")
		}
		result.Detail = "缺少按不同分支触发的独立入口或原生条件节点。请核对分支规则，脚本内判断不能代替该结构。"
	case "FAILURE_NOTIFICATION":
		if target := r.failureConsumer(id); target != "" {
			result.Evidence = []string{id, target}
			return pending("已有独立失败触发关系，请核对失败退出条件、通知动作及收件人。")
		}
		result.Detail = "缺少仅由本链失败触发的独立通知入口。请补充失败触发规则并确认收件人。"
	case "BUILD":
		for _, node := range items(r.canvas["nodes"]) {
			n := field(obj(node), "id")
			if at(node, "operation") == "BUILD" && r.reaches(id, n, "") {
				return ok(n)
			}
		}
	case "BUILD_BEFORE_DEPLOY":
		// A single success-only path is sufficient unless the user named
		// separate flows or stages on different machines.
		if len(r.deployments) == 0 || len(r.starts) > 1 && slices.ContainsFunc(r.consumers(), func(s object) bool { return !r.success(s) }) {
			return result
		}
		if proof := r.ordered("BUILD"); len(proof) > 0 {
			return ok(append(proof, r.deployments...)...)
		}
		if proof := r.ordered("PARALLEL"); len(proof) > 0 {
			for _, node := range items(r.canvas["nodes"]) {
				n := field(obj(node), "id")
				if at(node, "operation") == "BUILD" && r.reaches(proof[0], n, "") && r.reaches(n, proof[1], "") {
					return ok(append(proof, n)...)
				}
			}
		}
	case "SERVERS", "RUNTIME":
		if c.Kind == "RUNTIME" {
			scoped = r.starts
		}
		var actual, proof []string
		for _, s := range scoped {
			proof = append(proof, field(s, "id"))
			for _, v := range items(at(s, "start", "execution", "serverIds")) {
				host, _ := v.(string)
				if !slices.Contains(actual, host) {
					actual = append(actual, host)
				}
			}
		}
		if len(actual) == len(c.IDs) && !slices.ContainsFunc(c.IDs, func(host string) bool { return !slices.Contains(actual, host) }) {
			return ok(append(proof, actual...)...)
		}
		result.Detail = "执行目标与指定集合不一致，请逐项核对 serverIds 和所属入口。"
	case "repositories", "services", "environmentSets", "artifacts":
		want := c.IDs[0]
		if c.Kind == "repositories" && findObject(items(at(root, "start", "sources")), "repositoryId", want) != nil || c.Kind == "environmentSets" && findObject(items(at(root, "start", "environmentEntries")), "environmentSetId", want) != nil {
			return ok(id, want)
		}
		if c.Kind == "services" {
			for _, s := range scoped {
				if at(s, "start", "release", "serviceId") == want {
					return ok(field(s, "id"), want)
				}
			}
		}
		if c.Kind == "artifacts" && (findObject(r.outputs, "artifactDefinitionId", want) != nil || findObject(r.artifacts("部署入口"), "artifactDefinitionId", want) != nil) {
			return ok(want)
		}
	case "BRANCH":
		for _, v := range items(at(root, "start", "sources")) {
			repo := field(obj(v), "repositoryId")
			pinned := c.Commit != "" && slices.Contains(c.IDs, repo) && at(v, "ref", "kind") == "COMMIT" && at(v, "ref", "value") == c.Commit
			if configuredAgentBranch(obj(v)) != c.Match && !pinned {
				continue
			}
			for _, rule := range r.rules {
				if rule["repositoryId"] == repo && draftSourceRule(rule) && rule["ref"] != "refs/heads/"+c.Match {
					return result
				}
			}
			return ok(id, repo)
		}
	case "PUSH", "TAG", "POLL", "TIMER":
		found := false
		for _, rule := range r.rules {
			if rule["flowId"] != id {
				continue
			}
			switch c.Kind {
			case "TAG":
				if draftSourceRule(rule) && (rule["tagPattern"] == nil || c.Match != "" && rule["tagPattern"] != c.Match) {
					return result
				}
				found = found || rule["kind"] == "WEBHOOK" && rule["tagPattern"] != nil
			case "PUSH":
				found = found || rule["kind"] == "WEBHOOK" && rule["tagPattern"] == nil && rule["repositoryId"] != nil
			default:
				found = found || rule["kind"] == "CRON" && rule["cronMode"] == c.Match
			}
		}
		if found {
			return ok(id)
		}
		result.Detail = "请核对该入口的触发类型及范围。"
	case "RELEASE_APPROVAL":
		// FLOW_V2 cannot represent a blocking approval at deployment time.
		// Keep the unmet condition in the receipt, including after adoption.
		result.Detail = "当前草稿不能在部署或切流前暂停等待审批。请将需审批的操作拆为独立手动入口，审批通过后再运行。"
	case "MANUAL":
		if len(r.rules) == 0 {
			return ok(id)
		}
	case "PRODUCER":
		for _, start := range scoped {
			matched := false
			for _, rule := range r.rules {
				if rule["kind"] != "UPSTREAM" || rule["flowId"] != start["id"] {
					continue
				}
				if rule["upstreamFlowId"] != c.IDs[0] || c.Match == "SUCCESS" && rule["upstreamStatus"] != "SUCCESS" {
					return result
				}
				matched = true
			}
			if !matched {
				return result
			}
		}
		return ok(c.IDs[0], field(scoped[0], "id"))
	case "UPSTREAM_SUCCESS":
		var proof []string
		for _, s := range scoped {
			if c.Match == "SUCCESS" {
				if !r.successTrigger(s) {
					result.Detail = "缺少上游成功时触发的规则。"
					return result
				}
			} else if !r.success(s) {
				result.Detail = "缺少同一生产入口的成功触发或 UPSTREAM 产物输入。"
				return result
			}
			proof = append(proof, field(s, "id"))
		}
		return ok(proof...)
	case "NO_DEPLOY":
		if len(r.deployments) == 0 && len(r.starts) == 1 {
			return ok(id)
		}
	case "DEPLOY_ONCE":
		return pending("请核对触发事件的去重条件和实际运行记录。一个部署节点不能证明重复事件只部署一次。")
	case "NO_BUILD":
		for _, s := range scoped {
			if len(items(at(s, "start", "sources"))) > 0 {
				return result
			}
			for nodeID, n := range r.nodes {
				if (n["operation"] == "BUILD" || n["operation"] == "CHECKOUT") && r.reaches(field(s, "id"), nodeID, "") {
					return result
				}
			}
		}
		return ok(field(scoped[0], "id"))
	case "OUTPUTS":
		if len(r.outputs) == c.Count {
			return ok(field(obj(items(r.canvas["endpoints"])[0]), "endId"))
		}
	case "ARTIFACT_KIND", "UPSTREAM_IMAGE":
		var matches []string
		for _, item := range r.artifacts(c.Scope) {
			key := field(obj(item), "artifactDefinitionId")
			def := r.definitions[key]
			if c.Match == "MANIFEST" {
				// A FILE binding establishes the type, not valid Compose contents.
				ext := strings.ToLower(path.Ext(field(def, "relative_path")))
				if def["kind"] != "FILE" || ext != ".yaml" && ext != ".yml" {
					continue
				}
			} else if def["kind"] != c.Match {
				continue
			}
			if c.Kind == "UPSTREAM_IMAGE" && at(item, "source") != "UPSTREAM" {
				continue
			}
			// A union of all inputs cannot prove that each deployment uses
			// the same image. Check the individual entries before counting.
			if c.Shared && slices.ContainsFunc(scoped, func(s object) bool {
				input := findObject(items(at(s, "start", "artifacts")), "artifactDefinitionId", key)
				return input["source"] != "UPSTREAM" || !r.success(s)
			}) {
				continue
			}
			matches = append(matches, key)
		}
		if c.Count > 0 && len(matches) == c.Count || c.Count == 0 && len(matches) > 0 {
			return ok(matches...)
		}
		result.Detail = "请核对已绑定的产物类型、数量和消费来源。"
		if c.Shared {
			result.Detail = "各部署入口须从同一成功上游引用相同的镜像定义。"
		}
	case "HISTORY", "SAME_RUN", "FIXED":
		inputs := r.artifacts(c.Scope)
		if len(inputs) == 0 {
			return result
		}
		if c.Kind == "SAME_RUN" && len(inputs) > 1 {
			if !slices.ContainsFunc(inputs, func(v any) bool {
				return at(v, "source") != "CURRENT" || findObject(r.outputs, "artifactDefinitionId", field(obj(v), "artifactDefinitionId")) == nil
			}) {
				return ok(id)
			}
			if !slices.ContainsFunc(scoped, func(s object) bool { return !r.success(s) }) {
				producer := ""
				for _, rule := range r.rules {
					if rule["kind"] != "UPSTREAM" {
						continue
					}
					current := field(rule, "upstreamFlowId")
					if producer != "" && producer != current {
						return result
					}
					producer = current
				}
				if producer != "" {
					return ok(producer)
				}
			}
		}
		var proof []string
		dynamic := false
		for _, v := range inputs {
			switch at(v, "source") {
			case "FIXED":
				if c.Kind == "FIXED" && at(v, "artifactId") == c.Match {
					return ok(c.Match)
				}
			case "RUN_PARAMETER":
				dynamic = true
			default:
				return result
			}
			proof = append(proof, field(obj(v), "artifactDefinitionId"))
		}
		if c.Kind == "FIXED" {
			return result
		}
		if c.Kind == "SAME_RUN" {
			if dynamic {
				return pending("运行时须核对全部版本来自同一次构建。")
			}
			if !r.commonRun || len(proof) < 2 {
				return result
			}
		}
		return ok(proof...)
	case "CHECK_BEFORE_BUILD":
		if evidence := r.preBuildEvidence(); len(evidence) > 0 {
			return ok(evidence...)
		}
		result.Detail = "请在构建前单独添加检查，确认没有绕过检查的构建路径。"
	case "CHECK_AFTER_DEPLOY":
		if evidence := r.postDeployEvidence(); len(evidence) > 0 {
			return ok(evidence...)
		}
		result.Detail = "请在每个部署入口的部署命令之后单独添加检查节点，确保所有路径都经过该检查。"
	case "PARALLEL_JOIN", "CHECK_BEFORE_DEPLOY":
		// An external producer is outside the reviewed fragment. Its trigger
		// and inputs have a separate UPSTREAM_SUCCESS check.
		if c.Scope == "上游入口" && len(r.starts) == 1 {
			return pending("请在上游构建入口核对并行分支和汇合。此草稿仅包含消费入口。")
		}
		op := "PARALLEL"
		if c.Kind == "CHECK_BEFORE_DEPLOY" {
			op = "CHECK"
		}
		if evidence := r.ordered(op); len(evidence) > 0 {
			return ok(evidence...)
		}
		result.Detail = "请核对从每个分支到汇合、检查和部署的所有路径。"
	default:
		result.Status, result.Detail = "UNVERIFIED", "该项需要进一步人工复核。"
	}
	return result
}

var draftShellBuild = regexp.MustCompile(`(?m)(?:^|;|&&|\|\|)\s*(?:(?:sudo|exec|command)\s+)?(?:docker\s+(?:build|buildx\s+build|compose\s+build)|git\s+clone|go\s+build|npm\s+run\s+build|make)(?:\s|$)`)
var draftLiteralLatest = regexp.MustCompile(`(?i):latest(?:\s|["'\x60]|$)`)

func (r draftReview) inspect(criteria []draftCriterion) []draftCheck {
	checks := make([]draftCheck, 0, len(criteria)+1)
	for _, c := range criteria {
		checks = append(checks, r.check(c))
	}
	// A binding alone does not prove which image or file an arbitrary script
	// will consume. Flag uncertainty; never use script text as positive proof.
	if len(criteria) > 0 {
		scripts := []string{}
		note := "脚本未执行，请核对实际动作、版本引用及检查结果。"
		for _, v := range items(r.canvas["nodes"]) {
			if at(v, "shell", "command") == nil && at(v, "build", "buildCommand") == nil && at(v, "build", "installCommand") == nil {
				continue
			}
			scripts = append(scripts, field(obj(v), "id"))
			if script, _ := at(v, "shell", "command").(string); draftLiteralLatest.MatchString(script) {
				note = "发现 latest 引用，无法证实脚本使用所选版本，请改用对应产物变量。"
			}
		}
		if len(scripts) > 0 {
			checks = append(checks, draftCheck{draftCriterion: draftCriterion{Kind: "SCRIPT", Scope: "执行步骤", Label: "脚本实际行为"}, Origin: "PROJECT", Status: "UNVERIFIED", Detail: note, Evidence: scripts})
		}
	}
	return checks
}

// Recheck the actual remapped fragment inside the adoption transaction. The
// caller's positions can move nodes but cannot waive a changed condition.
func (q *request) recheckDraft(project string, definition, fragment, binding object) ([]draftCheck, error) {
	if definition["requirements"] == nil {
		return nil, nil
	}
	var old []draftCheck
	var rules []object
	var deployments []string
	if json.Unmarshal([]byte(encode(definition["requirements"])), &old) != nil || json.Unmarshal([]byte(encode(definition["triggers"])), &rules) != nil || json.Unmarshal([]byte(encode(definition["deploymentNodeIds"])), &deployments) != nil {
		return nil, reject(409, "草稿核验记录无效，请重新生成")
	}
	var criteria []draftCriterion
	for _, item := range old {
		if item.Origin == "USER" {
			criteria = append(criteria, item.draftCriterion)
		}
	}
	defs := map[string]object{}
	if slices.ContainsFunc(criteria, func(c draftCriterion) bool { return c.Kind == "ARTIFACT_KIND" || c.Kind == "UPSTREAM_IMAGE" }) {
		rows, err := q.rows("select id,kind,relative_path from project_artifact_definitions where project_id=? and id in ("+q.listParam()+")", project, encode(draftDefinitionIDs(fragment)))
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			defs[field(row, "id")] = row
		}
	}
	checks := newDraftReview(fragment, rules, defs, binding, deployments).inspect(criteria)
	for i, c := range checks {
		if i >= len(old) || old[i].Status == "SATISFIED" && c.Status != "SATISFIED" {
			return nil, reject(409, "实际写入与草稿中的明确要求不一致，请刷新后重试")
		}
	}
	return checks, nil
}

func draftDefinitionIDs(canvas object) []string {
	var ids []string
	for _, n := range items(canvas["nodes"]) {
		for _, key := range []string{"start", "finish"} {
			for _, v := range items(at(n, key, "artifacts")) {
				ids = append(ids, field(obj(v), "artifactDefinitionId"))
			}
		}
	}
	return ids
}

// Every reachable build in the main entry must pass the preflight.
// A branch-local check cannot stand in for a shared prerequisite.
func (r draftReview) preBuildEvidence() []string {
	if len(r.starts) == 0 {
		return nil
	}
	root := field(r.starts[0], "id")
	end := field(obj(items(r.canvas["endpoints"])[0]), "endId")
	var builds []string
	for _, v := range items(r.canvas["nodes"]) {
		id := field(obj(v), "id")
		if at(v, "operation") == "BUILD" && r.reaches(root, id, "") && r.reaches(id, end, "") {
			builds = append(builds, id)
		}
	}
	if len(builds) == 0 {
		return nil
	}
	for _, v := range items(r.canvas["nodes"]) {
		check := field(obj(v), "id")
		if at(v, "operation") == "CHECK" && !slices.ContainsFunc(builds, func(build string) bool { return r.reaches(root, build, check) }) {
			return append([]string{check}, builds...)
		}
	}
	return nil
}

// A check on a parallel branch, a preflight with a convincing name or an
// optional path does not verify the deployed service. Check each entry.
func (r draftReview) postDeployEvidence() []string {
	var proof []string
	for _, deploy := range r.deployments {
		if r.nodes[deploy]["operation"] != "SHELL" {
			return nil
		}
		end := ""
		for _, raw := range items(r.canvas["endpoints"]) {
			start := field(obj(raw), "startId")
			if r.reaches(start, deploy, "") {
				end = field(obj(raw), "endId")
				if r.reaches(start, end, deploy) {
					return nil
				}
				break
			}
		}
		if end == "" || !r.reaches(deploy, end, "") {
			return nil
		}
		found := false
		for _, v := range items(r.canvas["nodes"]) {
			check := field(obj(v), "id")
			if at(v, "operation") == "CHECK" && r.reaches(deploy, check, "") && r.reaches(check, end, "") && !r.reaches(deploy, end, check) {
				proof = append(proof, deploy, check)
				found = true
				break
			}
		}
		if !found {
			return nil
		}
	}
	return proof
}
