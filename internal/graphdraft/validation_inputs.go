package graphdraft

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
)

var (
	publicationSHA         = regexp.MustCompile("(?i)^([a-f0-9]{40}|[a-f0-9]{64})$")
	publicationKey         = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]{0,63}$")
	publicationArtifactKey = regexp.MustCompile("^[A-Z][A-Z0-9_]{0,63}$")
	publicationImagePart   = regexp.MustCompile("^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$")
	publicationAbsolute    = regexp.MustCompile("^[A-Za-z]:")
)

func hasPathControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 32 || r == 127 })
}

func publicationRef(ref Object) bool {
	name := str(ref, "value")
	switch ref["kind"] {
	case "COMMIT":
		return publicationSHA.MatchString(name)
	case "BRANCH", "TAG":
	default:
		return false
	}
	if name == "" || len(utf16.Encode([]rune(name))) > 255 || name == "@" || name[0] == '-' || strings.HasSuffix(name, ".") || strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.ContainsAny(name, " ~^:?*[\\]") || hasPathControl(name) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func safePublicationRelative(s string) bool {
	return s != "" && !strings.HasPrefix(s, "/") && !publicationAbsolute.MatchString(s) && !strings.Contains(s, "\\") && !slices.Contains(strings.Split(s, "/"), "..") && !hasPathControl(s)
}

func publicationPath(s string) bool {
	s = strings.TrimSpace(s)
	return s == "" || safePublicationRelative(s)
}

func publicationFile(s string) bool {
	return safePublicationRelative(s) && path.Clean(s) != "." && !strings.HasSuffix(s, "/") && !slices.Contains(strings.Split(strings.ToLower(s), "/"), ".git")
}

func publicationEnvironment(flow, start Object, sources map[string]bool) (map[string]bool, Object) {
	config := publicationMap(start["start"])
	entries := list(config, "environmentEntries")
	legacy := entries == nil
	if legacy {
		if dotenv := publicationMap(config["dotenv"]); dotenv != nil {
			row := maps.Clone(dotenv)
			row["kind"] = "FILE"
			entries = append(entries, row)
		}
		if config["environmentSetId"] != nil {
			entries = append(entries, Object{"kind": "SET", "environmentSetId": config["environmentSetId"]})
		}
		for _, raw := range list(config, "variables") {
			row := maps.Clone(publicationMap(raw))
			if row == nil {
				return nil, executionDiagnostic(flow, start, "start.variables", "变量名不合法或已保留")
			}
			row["kind"] = "VARIABLE"
			entries = append(entries, row)
		}
	}
	report := func(k, message string) Object { return executionDiagnostic(flow, start, k, message) }
	declared := map[string]bool{}
	for i, raw := range entries {
		entry := publicationMap(raw)
		field := fmt.Sprintf("start.environmentEntries.%d", i)
		switch entry["kind"] {
		case "FILE":
			if legacy {
				field = "start.dotenv"
			}
			if !sources[str(entry, "sourceId")] {
				return nil, report(field+".sourceId", "请选择变量文件的源码项")
			}
			if !publicationFile(str(entry, "path")) {
				return nil, report(field+".path", "请填写仓库内的相对文件路径")
			}
		case "SET":
			if str(entry, "environmentSetId") == "" {
				return nil, report(field+".environmentSetId", "请选择项目变量集合")
			}
		case "VARIABLE":
			key := str(entry, "key")
			if legacy {
				field = "start.variables." + key
			}
			if !publicationKey.MatchString(key) || !safeGraphID(key) || strings.HasPrefix(strings.ToUpper(key), "VEYOPS_") {
				if !legacy {
					field += ".key"
				}
				return nil, report(field, "变量名不合法或已保留")
			}
			if _, ok := declared[key]; legacy && ok {
				return nil, report(field, "变量名不能重复")
			}
			if (entry["value"] == nil) == (entry["credentialId"] == nil) {
				return nil, report(field, "请填写普通值或选择一项凭据")
			}
			if v := str(entry, "value"); strings.ContainsRune(v, 0) || hasPlainCredential(v) {
				return nil, report(field, "普通值包含不支持的字符或明文凭据，请使用凭据引用存放敏感值")
			}
			declared[key] = entry["credentialId"] == nil
		default:
			return nil, report(field, "不支持的环境变量来源")
		}
	}
	params, err := ReadRunParameters(config)
	if err != nil {
		return nil, report("start.parameters", err.Error())
	}
	for _, p := range params {
		if public, ok := declared[p.Key]; ok && (!public || !p.UseVariable) {
			return nil, report("start.parameters", "运行参数不能覆盖敏感变量，重用普通变量请显式选择")
		}
		declared[p.Key] = true
	}
	return declared, nil
}

func publicationImagePath(s string) bool {
	if len(s) > 255 {
		return false
	}
	for _, part := range strings.Split(s, "/") {
		if !publicationImagePart.MatchString(part) {
			return false
		}
	}
	return true
}

// A verifier must be causally downstream. Topological order alone also
// orders parallel siblings, which would permit false positive evidence.
func validVerification(flow Object, nodes []Object, write, check string) bool {
	if check == "" {
		return true
	}
	if write == "" || check == write {
		return false
	}
	parents := map[string][]string{}
	for _, v := range list(flow, "edges") {
		e := publicationMap(v)
		to := str(e, "to")
		parents[to] = append(parents[to], str(e, "from"))
	}
	after := map[string]bool{}
	for _, n := range nodes {
		id := str(n, "id")
		if id == write {
			if n["type"] != "SHELL" || publicationMap(n["shell"])["continueOnFailure"] == true {
				return false
			}
			after[id] = true
		} else {
			for _, from := range parents[id] {
				if after[from] {
					after[id] = true
				}
			}
		}
		if id == check {
			return after[id] && (n["type"] == "CHECK" || n["type"] == "SHELL") && publicationMap(n["shell"])["continueOnFailure"] != true
		}
	}
	return false
}

func validateFlowArtifacts(flow Object, nodes []Object) Object {
	start, end := nodes[0], nodes[len(nodes)-1]
	config, finish := publicationMap(start["start"]), publicationMap(end["finish"])
	atStart := func(id, msg string) Object { return executionDiagnostic(flow, start, id, msg) }
	atEnd := func(id, msg string) Object { return executionDiagnostic(flow, end, id, msg) }
	if d := publicationMap(config["deployment"]); d != nil {
		if str(d, "scope") == "" && str(publicationMap(config["release"]), "serviceId") == "" {
			return atStart("start.deployment.scope", "请选择服务或填写共享部署范围")
		}
		if id := str(d, "writeNodeId"); id != "" && !slices.ContainsFunc(nodes, func(n Object) bool { return n["id"] == id && n["type"] == "SHELL" }) {
			return atStart("start.deployment.writeNodeId", "请选择本入口的部署命令")
		}
		if !validVerification(flow, nodes, str(d, "writeNodeId"), str(d, "verificationNodeId")) {
			return atStart("start.deployment.verificationNodeId", "请指定部署命令及其下游检查或命令节点，两个步骤均须在失败时停止")
		}
	}
	if release := publicationMap(config["release"]); release != nil {
		for _, k := range slices.Sorted(maps.Keys(release)) {
			if k != "serviceId" {
				return atStart("start.release."+k, "在「引用产物」设置来源，发布仅关联项目服务")
			}
		}
		if str(release, "serviceId") == "" {
			return atStart("start.release.serviceId", "请选择发布的项目服务")
		}
	}
	for _, k := range []string{"saveWorkspace", "workspaceDefinitionId", "pathArtifactDefinitionIds", "images", "requireRelease"} {
		if finish[k] != nil {
			return atEnd("finish."+k, "请使用工作区保留策略、统一的产物登记和命令执行结果")
		}
	}
	workspace := false
	builds := map[string]bool{}
	for _, n := range nodes {
		switch n["type"] {
		case "DEPLOY_ARTIFACT", "ROLLBACK_ARTIFACT", "APPROVAL", "HEALTH_CHECK":
			return executionDiagnostic(flow, n, "operation", "请移除旧受管发布节点，使用命令节点设置部署和检查")
		case "CHECKOUT", "SHELL", "CHECK", "BUILD":
			workspace = true
		}
		if n["type"] == "BUILD" && str(publicationMap(n["build"]), "dockerfilePath") != "" {
			builds[str(n, "id")] = true
		}
	}
	keys, inputs := map[string]bool{}, map[string]string{}
	for i, raw := range list(config, "artifacts") {
		input := publicationMap(raw)
		key, id := str(input, "key"), str(input, "artifactDefinitionId")
		field := fmt.Sprintf("start.artifacts.%d.", i)
		if input["key"] != nil {
			if !publicationArtifactKey.MatchString(key) || keys[key] {
				return atStart(field+"key", "旧产物变量标识须以大写字母开头，可包含大写字母、数字和下划线，且不可重复")
			}
			keys[key] = true
		}
		if previous, ok := inputs[id]; ok && (key == "" || previous == "") {
			return atStart(field+"artifactDefinitionId", "同一执行流只能引用此产物一次")
		}
		inputs[id] = key
		if (input["source"] == nil || input["source"] == "CURRENT") && !workspace {
			return atStart(field+"source", "引用本次产物需要执行工作区动作")
		}
		if id := str(input, "consumerNodeId"); id != "" && (input["source"] != "RUN_PARAMETER" || !slices.ContainsFunc(nodes, func(n Object) bool {
			return n["id"] == id && (n["type"] == "SHELL" || n["type"] == "CHECK" || n["type"] == "BUILD")
		})) {
			return atStart(field+"consumerNodeId", "请选择本入口使用此版本的执行节点")
		}
		if input["defaultArtifactId"] != nil && input["source"] != "RUN_PARAMETER" {
			return atStart(field+"defaultArtifactId", "只有运行时选择的版本可以设置默认值")
		}
		if input["source"] == "FIXED" {
			if str(input, "artifactId") == "" {
				return atStart(field+"artifactId", "请选择固定的产物版本")
			}
		} else if str(input, "artifactId") != "" {
			return atStart(field+"artifactId", "只有固定版本来源可设置产物版本")
		}
	}
	outputs := map[string]bool{}
	for i, raw := range list(finish, "artifacts") {
		output := publicationMap(raw)
		id := str(output, "artifactDefinitionId")
		field := fmt.Sprintf("finish.artifacts.%d.", i)
		if !workspace {
			return atEnd(field+"artifactDefinitionId", "登记本次产物需要执行工作区动作")
		}
		if outputs[id] {
			return atEnd(field+"artifactDefinitionId", "同一产物只需登记一次")
		}
		outputs[id] = true
		if build := str(output, "buildNodeId"); build != "" && !builds[build] {
			return atEnd(field+"buildNodeId", "请选择此流中产生该镜像的 Dockerfile 构建节点")
		}
		if output["pushRepository"] != nil && (str(output, "pushRegistryId") == "" || !publicationImagePath(str(output, "pushRepository"))) {
			return atEnd(field+"pushRepository", "请选择镜像仓库并填写不含地址、标签和 Digest 的仓库路径")
		}
	}
	return nil
}
