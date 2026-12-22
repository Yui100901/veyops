package graphdraft

import (
	"encoding/json"
	"maps"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

// DraftFields is the editable project graph contract. A legacy flow may be
// viewed, but only FLOW_V2 canvases can be submitted as project drafts.
func DraftFields(definition Object) (Object, error) {
	if err := ValidateDraftDTO(definition); err != nil {
		return nil, err
	}
	canvas, _ := definition["canvas"].(Object)
	if str(canvas, "model") != "FLOW_V2" {
		return nil, &Issue{Field: "model", Message: "执行图仅支持 FLOW_V2 画布"}
	}
	return prepareFields(canvas)
}

// CanvasFields validates the raw canvas, including old per-node models.
// Callers must still compile to check complete paths and publication rules.
func CanvasFields(canvas Object) (Object, error) {
	if err := dtoDiagnostic("canvas", dtoCanvas(canvas)); err != nil {
		return nil, err
	}
	return prepareFields(canvas)
}

func prepareFields(input Object) (Object, error) {
	// Assigning implicit references must not change the author's submitted
	// plan or the stored version from which a candidate is compiled.
	canvas := maps.Clone(input)
	for _, k := range []string{"nodes", "templates"} {
		raw := list(input, k)
		nodes := make([]any, len(raw))
		for i, item := range raw {
			nodes[i] = maps.Clone(item.(Object))
		}
		canvas[k] = nodes
	}
	assignReferences(canvas)
	byID := map[string]Object{}
	used := map[string]bool{}
	simplified := func(n Object) bool { return canvas["model"] == "FLOW_V2" || n["model"] == "FLOW_V2" }
	for _, k := range []string{"nodes", "templates"} {
		for _, raw := range list(canvas, k) {
			n := raw.(Object)
			id := str(n, "id")
			if simplified(n) {
				if err := checkSimplifiedFields(n); err != nil {
					return nil, err
				}
			}
			if (n["type"] == "FUNCTION") != (n["operation"] != nil) {
				return nil, &Issue{Node: id, Field: "operation", Section: "execution", Message: "功能节点必须选择有效的执行方式"}
			}
			if used[id] {
				return nil, &Issue{Message: "画布节点和功能节点库中的 ID 必须唯一"}
			}
			used[id] = true
			if k == "nodes" {
				byID[id] = n
			}
			if nodeHasCredential(n) {
				return nil, &Issue{Message: "节点配置包含明文凭据，请移除敏感值"}
			}
		}
	}
	// This endpoint returns the normalized canvas before path derivation.
	// Reject broken links, but leave unfinished paths editable.
	seen := map[[3]string]bool{}
	for _, raw := range list(canvas, "edges") {
		edge := raw.(Object)
		from, to := str(edge, "from"), str(edge, "to")
		a, b := byID[from], byID[to]
		if a == nil || b == nil || from == to {
			return nil, &Issue{Message: "连线必须连接画布中两个不同的节点"}
		}
		if simplified(a) != simplified(b) {
			return nil, &Issue{Node: from, Edge: edge, Message: "同一条连线的节点须使用相同的编排类型"}
		}
		if a["type"] == "END" || b["type"] == "START" {
			return nil, &Issue{Message: "开始节点只允许出线，结束节点只允许入线"}
		}
		key := [3]string{from, to, str(edge, "when")}
		if seen[key] {
			return nil, &Issue{Node: from, Edge: edge, Message: "相同出口不能重复连接同一节点"}
		}
		seen[key] = true
	}
	starts := map[string]bool{}
	for _, raw := range list(canvas, "endpoints") {
		endpoint := raw.(Object)
		id := str(endpoint, "startId")
		a, b := byID[id], byID[str(endpoint, "endId")]
		if a["type"] != "START" || b["type"] != "END" {
			return nil, &Issue{Message: "执行流必须配对画布中的开始节点和结束节点"}
		}
		if simplified(a) != simplified(b) {
			return nil, &Issue{Node: id, Message: "开始节点和结束节点须使用相同的编排类型"}
		}
		if simplified(a) {
			for _, key := range []string{"inputBindings", "outputBindings", "environmentBindings", "serviceId", "edgeSelections"} {
				if _, ok := endpoint[key]; ok {
					return nil, dtoNodeIssue(a, key, "执行流通过控制连线决定步骤顺序，请移除旧绑定")
				}
			}
		}
		if starts[id] {
			return nil, &Issue{Message: "一个开始节点只能配对一个结束节点"}
		}
		starts[id] = true
	}
	return canvas, nil
}

func dtoNodeIssue(n Object, field, message string) *Issue {
	issue := &Issue{Node: str(n, "id"), Field: field, Section: "execution", Severity: "ERROR", Message: "「" + str(n, "name") + "」 · " + message}
	if n["type"] == "START" {
		issue.Flow = issue.Node
	}
	return issue
}

func validProbeValue(v any) bool {
	return flowsteps.Scalar("NUMBER", v) || flowsteps.Scalar("BOOLEAN", v) || flowsteps.Scalar("TEXT", v) && !flowsteps.Sensitive(v) && !hasPlainCredential(v.(string))
}

func checkSimplifiedFields(n Object) error {
	step, reason := flowsteps.Resolve(n, nil)
	if reason != "" {
		return dtoNodeIssue(n, "stepVersion", reason)
	}
	if c := publicationMap(n["resourceQuery"]); c != nil {
		if c["roleId"] != nil && (c["grantId"] != nil || c["nodeId"] != nil) || c["roleId"] == nil && (c["grantId"] == nil || c["nodeId"] == nil) {
			return dtoNodeIssue(n, "resourceQuery", "请选择资源角色或具体查询授权与节点")
		}
		if step.Editor != "QUERY" || flowsteps.Sensitive(c["contains"]) || hasPlainCredential(str(c, "contains")) {
			return dtoNodeIssue(n, "resourceQuery", "请核对查询设置并移除敏感条件")
		}
	}
	if c := publicationMap(n["resourceSignal"]); c != nil {
		if step.Editor != "SIGNAL" || !flowsteps.PublicKey(str(c, "ruleKey")) || flowsteps.Sensitive(c["title"]) || hasPlainCredential(str(c, "title")) {
			return dtoNodeIssue(n, "resourceSignal", "请核对规则键并移除敏感内容")
		}
	}
	if c := publicationMap(n["operationCall"]); c != nil {
		if step.Editor != "OPERATION" || n["flowId"] != nil {
			return dtoNodeIssue(n, "operationCall", "此步骤不接受项目操作设置")
		}
		for key, v := range publicationMap(c["parameters"]) {
			if !flowsteps.PublicKey(key) || !validProbeValue(v) {
				return dtoNodeIssue(n, "operationCall", "项目操作仅支持普通类型的非敏感参数")
			}
		}
		for key, v := range publicationMap(c["outputs"]) {
			if !flowsteps.PublicKey(key) || v != "TEXT" && v != "BOOLEAN" && v != "NUMBER" {
				return dtoNodeIssue(n, "operationCall", "请核对操作结果字段及类型")
			}
		}
	}
	if c := publicationMap(n["resourceAction"]); c != nil {
		if c["roleId"] != nil && (c["grantId"] != nil || c["target"] != nil) || c["roleId"] == nil && (c["grantId"] == nil || c["target"] == nil) {
			return dtoNodeIssue(n, "resourceAction", "请选择资源角色或具体授权与目标")
		}
		if step.Type != "RESOURCE_ACTION" {
			return dtoNodeIssue(n, "resourceAction", "此步骤不接受资源行为设置")
		}
		for key, v := range publicationMap(c["parameters"]) {
			if !flowsteps.PublicKey(key) || !validProbeValue(v) {
				return dtoNodeIssue(n, "resourceAction", "仅支持普通类型的非敏感参数")
			}
		}
		if c["outputField"] != nil && !flowsteps.PublicKey(str(c, "outputField")) {
			return dtoNodeIssue(n, "resourceAction", "请移除敏感结果字段")
		}
	}
	if c := publicationMap(n["confirmation"]); c != nil && flowsteps.Sensitive(c["prompt"]) {
		return dtoNodeIssue(n, "confirmation", "请移除敏感内容")
	}
	if c := publicationMap(n["iteration"]); c != nil {
		for _, v := range list(c, "items") {
			if !validProbeValue(v) {
				return dtoNodeIssue(n, "iteration", "请移除敏感内容")
			}
		}
		if flowsteps.Sensitive(c["value"]) {
			return dtoNodeIssue(n, "iteration", "请移除敏感内容")
		}
		for _, v := range publicationMap(publicationMap(c["probe"])["settings"]) {
			if !validProbeValue(v) {
				return dtoNodeIssue(n, "iteration", "请移除敏感内容")
			}
		}
	}
	if msg := step.CheckSettings(n, false); msg != "" {
		return dtoNodeIssue(n, "settings", msg)
	}
	for _, v := range publicationMap(n["settings"]) {
		if t, ok := v.(string); ok && (hasPlainCredential(t) || flowsteps.Sensitive(t)) {
			return dtoNodeIssue(n, "settings", "步骤参数不能包含明文凭据")
		}
	}

	for _, field := range []string{"contract", "buildLocation", "sameHostRelease", "declaredPorts", "moduleId", "moduleVersion",
		"inputDefaults", "environmentDefaults", "inputs", "outputs", "environmentSet", "registerArtifacts", "loadEnvironment"} {
		if _, ok := n[field]; ok {
			return dtoNodeIssue(n, field, "新流程使用开始配置和结尾核对规则，请移除旧字段")
		}
	}
	for _, section := range []struct {
		name   string
		fields []string
	}{
		{"checkout", []string{"repositoryId", "mode", "branch", "tag", "commitSha"}},
		{"shell", []string{"serverId", "location", "params", "outputs", "artifacts", "artifactPath"}},
		{"build", []string{"repositoryId", "branch", "commitSha", "buildLocation", "buildImage", "artifactType", "outputPath", "artifacts", "registryId", "imageRepository", "dependencies"}},
		{"deploy", []string{"deployPath", "artifactPath", "composeSource"}},
		{"approval", []string{"releaseNodeId", "buildNodeId"}},
	} {
		config, _ := n[section.name].(Object)
		for _, field := range section.fields {
			if _, ok := config[field]; ok {
				return dtoNodeIssue(n, section.name+"."+field, "请在开始节点配置运行资源，在结束节点配置交付")
			}
		}
	}
	start, _ := n["start"].(Object)
	if start != nil && n["type"] != "START" {
		return dtoNodeIssue(n, "start", "仅开始节点可配置运行资源")
	}
	if start["environmentEntries"] != nil && (start["dotenv"] != nil || start["environmentSetId"] != nil || start["variables"] != nil) {
		return dtoNodeIssue(n, "start.environmentEntries", "请统一使用环境变量列表，移除旧来源字段")
	}
	if n["finish"] != nil && n["type"] != "END" {
		return dtoNodeIssue(n, "finish", "仅结束节点可配置交付结果")
	}
	return nil
}

// Mirror redactTaskLog's assignment syntax, including ECMAScript whitespace
// and its unchanged [REDACTED] placeholder.
var dtoCredential = regexp.MustCompile(`(?i)((?:password|api[_-]?key|access[_-]?token|secret)[\s\p{Z}\x0b\x{feff}]*[=:][\s\p{Z}\x0b\x{feff}]*)[^\s\p{Z}\x0b\x{feff}]+`)

func hasPlainCredential(text string) bool {
	return text != "" && dtoCredential.ReplaceAllString(text, "${1}[REDACTED]") != text
}

func nodeHasCredential(n Object) bool {
	for _, pair := range [][2]string{
		{"", "message"}, {"condition", "value"}, {"shell", "command"}, {"build", "installCommand"}, {"build", "buildCommand"},
		{"deploy", "startCommand"}, {"deploy", "stopCommand"}, {"deploy", "healthCheckCommand"},
	} {
		config := n
		if pair[0] != "" {
			config, _ = n[pair[0]].(Object)
		}
		if hasPlainCredential(str(config, pair[1])) {
			return true
		}
	}
	branch, _ := n["branch"].(Object)
	for _, raw := range list(branch, "cases") {
		c := raw.(Object)
		if hasPlainCredential(str(c, "value")) || hasPlainCredential(str(c, "label")) {
			return true
		}
	}
	choice, _ := n["switch"].(Object)
	for _, raw := range list(choice, "cases") {
		if hasPlainCredential(raw.(string)) {
			return true
		}
	}
	contains := func(v any) bool {
		if v == nil {
			return false
		}
		b, err := json.Marshal(v)
		return err != nil || hasPlainCredential(string(b))
	}
	if contains(n["inputDefaults"]) || contains(n["environmentDefaults"]) {
		return true
	}
	if n["type"] == "FUNCTION" {
		for _, key := range []string{"inputs", "outputs"} {
			for _, raw := range list(n, key) {
				if contains(raw.(Object)["defaultValue"]) {
					return true
				}
			}
		}
	}
	return false
}

// ValidateReferences runs after compilation so diagnostics can identify the
// first flow using a reserved name. Editing may temporarily use such names.
func ValidateReferences(definition Object) error {
	canvas, _ := definition["canvas"].(Object)
	for _, key := range []string{"nodes", "templates"} {
		for _, raw := range list(canvas, key) {
			n, _ := raw.(Object)
			ref := str(n, "referenceName")
			switch strings.ToLower(ref) {
			case "start", "env", "trigger", "context":
			default:
				if dtoReference(ref) == nil && safeGraphID(ref) {
					continue
				}
			}
			issue := &Issue{Node: str(n, "id"), Field: "referenceName", Severity: "ERROR", Message: "节点引用名无效或已被系统保留"}
			for _, flow := range list(definition, "flows") {
				f, _ := flow.(Object)
				for _, entry := range list(f, "nodes") {
					node, _ := entry.(Object)
					if node["id"] == issue.Node {
						issue.Flow = str(f, "id")
						return issue
					}
				}
			}
			return issue
		}
	}
	return nil
}
