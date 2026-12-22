package control

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/gitssh"
)

// Only published, reachable nodes participate. Reuse the typed graph projection
// used by archival protection, and resolve each resource kind in a single batch.
type graphResourceIndex map[string]map[string]object

func (q *request) indexedGraphResources(refs referenceList) (graphResourceIndex, error) {
	ids := map[string][]string{}
	for _, ref := range refs {
		kind := field(ref, "resourceType")
		ids[kind] = append(ids[kind], field(ref, "resourceId"))
	}
	index := graphResourceIndex{}
	for kind, keys := range ids {
		var sql string
		projectScoped := false
		switch kind {
		case "REPOSITORY":
			sql = "select id,clone_url from repositories where project_id=? and archived_at is null"
			projectScoped = true
		case "SERVICE":
			sql = "select id from services where project_id=? and archived_at is null"
			projectScoped = true
		case "ENVIRONMENT_SET":
			sql = "select id from project_environment_sets where project_id=? and archived_at is null"
			projectScoped = true
		case "CREDENTIAL":
			sql = "select id from credentials where status='ACTIVE'"
		case "SERVER":
			sql = `select s.id from servers s join credentials c on c.id=s.credential_id
    where s.is_active=1 and s.host_key_fingerprint is not null and s.host_key_fingerprint<>''
    and c.status='ACTIVE' and c.type in ('SSH_PASSWORD','SSH_KEY')`
		case "REGISTRY":
			sql = "select id from registries where 1=1"
		case "ARTIFACT":
			sql = `select id,artifact_definition_id from artifacts where project_id=? and lifecycle_state='ACTIVE'
   and temporary_root_id is null and pruned_at is null and archive_deleted_at is null`
			projectScoped = true
		case "ARTIFACT_DEFINITION":
			sql = `select d.id,d.kind,d.slug,d.relative_path,link.service_id from project_artifact_definitions d
     left join project_artifact_definition_services link on link.artifact_definition_id=d.id
     where d.project_id=?`
			projectScoped = true
		default:
			// A newly introduced reference must not bypass the publication gate.
			continue
		}
		var args []any
		if projectScoped {
			args = append(args, q.graphProject())
		}
		col := "id"
		if kind == "SERVER" {
			col = "s.id"
		} else if kind == "ARTIFACT_DEFINITION" {
			col = "d.id"
		}
		args = append(args, encode(keys))
		rows, err := q.rows(sql+" and "+col+" in ("+q.listParam()+")", args...)
		if err != nil {
			return nil, err
		}
		index[kind] = map[string]object{}
		for _, row := range rows {
			id := field(row, "id")
			if kind == "ARTIFACT_DEFINITION" {
				if first := index[kind][id]; first != nil {
					row["serviceIds"] = first["serviceIds"]
				}
				if svc := field(row, "service_id"); svc != "" {
					row["serviceIds"] = append(items(row["serviceIds"]), svc)
				}
			}
			index[kind][id] = row
		}
	}
	return index, nil
}

func validationIssue(flow, node object, id, message string) object {
	return object{"flowId": flow["id"], "nodeId": node["id"], "fieldId": id, "fieldSection": "execution", "message": "「" + field(node, "name") + "」 · " + message}
}

func (q *request) graphValidationResources(definition object) ([]object, error) {
	var refs referenceList
	refs.graph(src("GRAPH", "RUNNABLE", q.graphProject()), definition)
	index, err := q.indexedGraphResources(refs)
	if err != nil {
		return nil, err
	}
	for _, raw := range items(definition["flows"]) {
		flow := obj(raw)
		start := findObject(items(flow["nodes"]), "type", "START")
		if _, e := q.flowResourcePins(graphStart{project: q.graphProject(), flowID: field(flow, "id")}, flow, true); e != nil {
			var issue *problem
			if errors.As(e, &issue) {
				n := findObject(items(flow["nodes"]), "id", issue.planIssue["nodeId"])
				if n == nil {
					n = start
				}
				return []object{validationIssue(flow, n, field(issue.planIssue, "fieldId"), issue.message)}, nil
			}
			return nil, e
		}
		if issue, err := q.projectReadValues(q.graphProject(), flow, nil); err != nil {
			return nil, err
		} else if issue != nil {
			return []object{issue}, nil
		}
		if issue := index.checkFlowArtifacts(flow, start); issue != nil {
			return []object{issue}, nil
		}
		execution := obj(at(start, "start", "execution"))
		targets := items(execution["serverIds"])
		if execution["serverId"] != nil {
			targets = []any{execution["serverId"]}
		}
		for _, id := range targets {
			if index["SERVER"][identity(id)] == nil {
				return []object{validationIssue(flow, start, "start.execution.serverId", "执行服务器需要有效的 SSH 凭据和已确认的主机指纹")}, nil
			}
		}
	}
	// Keep the last field for each repeated resource, in first-seen type and ID
	// order, matching the existing editor's selection of an unavailable field.
	byType := map[string]map[string]object{}
	var kinds []string
	ids := map[string][]string{}
	for _, ref := range refs {
		kind, id := field(ref, "resourceType"), field(ref, "resourceId")
		if byType[kind] == nil {
			byType[kind] = map[string]object{}
			kinds = append(kinds, kind)
		}
		if byType[kind][id] == nil {
			ids[kind] = append(ids[kind], id)
		}
		byType[kind][id] = ref
	}
	for _, kind := range kinds {
		for _, id := range ids[kind] {
			if index[kind][id] != nil {
				continue
			}
			ref := byType[kind][id]
			location := field(ref, "flowName") + " → " + field(ref, "nodeName") + " → " + field(ref, "fieldId")
			return []object{{"flowId": ref["flowId"], "nodeId": ref["nodeId"], "fieldId": ref["fieldId"], "message": location + " · 引用的资源不存在、已停用或不属于当前项目"}}, nil
		}
	}
	for _, raw := range items(definition["flows"]) {
		if issues := index.checkFlowDirectories(obj(raw)); len(issues) > 0 {
			return issues, nil
		}
	}
	return nil, nil
}

func (index graphResourceIndex) checkFlowArtifacts(flow, start object) object {
	config := obj(start["start"])
	end := findObject(items(flow["nodes"]), "type", "END")
	check := func(id string, node object, fieldID, service string) (object, object) {
		fail := func(message string) object { return validationIssue(flow, node, fieldID, message) }
		def := index["ARTIFACT_DEFINITION"][id]
		if def == nil {
			return nil, fail("项目产物定义不存在")
		}
		if service != "" {
			if index["SERVICE"][service] == nil {
				return nil, fail("项目服务已归档或不存在")
			}
			if ids := items(def["serviceIds"]); len(ids) > 0 && !slices.Contains(ids, any(service)) {
				return nil, fail("该产物未关联此项目服务")
			}
		}
		if def["kind"] == "FILE" && field(def, "relative_path") == "" {
			return nil, fail("请先在产物定义中填写文件的相对路径")
		}
		return def, nil
	}
	variables := map[string]bool{}
	for i, raw := range items(config["artifacts"]) {
		input := obj(raw)
		prefix := fmt.Sprintf("start.artifacts.%d.", i)
		id := field(input, "artifactDefinitionId")
		def, issue := check(id, start, prefix+"artifactDefinitionId", field(obj(config["release"]), "serviceId"))
		if issue != nil {
			return issue
		}
		suffix := artifactEnvKey(field(def, "slug"))
		names := []string{suffix}
		if key := field(input, "key"); key != "" && key != suffix {
			names = append(names, key)
		}
		for _, name := range names {
			if variables[name] {
				return validationIssue(flow, start, prefix+"artifactDefinitionId", "产物环境变量 VEYOPS_ARTIFACT_"+name+" 重复，请选择不同标识的产物")
			}
			variables[name] = true
		}
		if fallback := field(input, "defaultArtifactId"); fallback != "" && index["ARTIFACT"][fallback]["artifact_definition_id"] != id {
			return validationIssue(flow, start, prefix+"defaultArtifactId", "默认版本不可用或不属于所选产物")
		}
		if input["source"] == "FIXED" && index["ARTIFACT"][field(input, "artifactId")]["artifact_definition_id"] != id {
			return validationIssue(flow, start, prefix+"artifactId", "固定版本不可用或不属于所选产物")
		}
	}
	for i, raw := range items(at(end, "finish", "artifacts")) {
		output := obj(raw)
		prefix := fmt.Sprintf("finish.artifacts.%d.", i)
		def, issue := check(field(output, "artifactDefinitionId"), end, prefix+"artifactDefinitionId", "")
		if issue != nil {
			return issue
		}
		if def["kind"] != "DOCKER_IMAGE" {
			if output["buildNodeId"] != nil {
				return validationIssue(flow, end, prefix+"buildNodeId", "只有 Docker 镜像可以选择构建节点")
			}
			if output["pushRegistryId"] != nil {
				return validationIssue(flow, end, prefix+"pushRegistryId", "只有 Docker 镜像可以设置推送仓库")
			}
		} else if output["buildNodeId"] == nil && !slices.ContainsFunc(items(flow["nodes"]), func(v any) bool {
			switch at(v, "type") {
			case "SHELL", "CHECK", "BUILD":
				return true
			}
			return false
		}) {
			return validationIssue(flow, end, prefix+"artifactDefinitionId", "请添加生成本次镜像的命令或构建节点")
		}
	}
	return nil
}

func graphSourceDirectory(cloneURL string) string {
	return strings.ToLower(graphCheckoutDirectory(cloneURL))
}

func graphCheckoutDirectory(cloneURL string) string {
	path := cloneURL
	if !gitssh.Valid(cloneURL) {
		canonical, err := repoURL(cloneURL)
		if err != nil {
			return ""
		}
		u, err := url.Parse(canonical)
		if err != nil {
			return ""
		}
		path = strings.TrimRight(u.EscapedPath(), "/")
	}
	name, err := url.PathUnescape(path[strings.LastIndexByte(path, '/')+1:])
	if err != nil || !utf8.ValidString(name) {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(name), ".git") {
		name = name[:len(name)-4]
	}
	if strings.TrimSpace(name) == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || strings.EqualFold(name, ".git") || strings.EqualFold(name, ".veyops") || len(name) > 1 && name[1] == ':' && (name[0] >= 'a' && name[0] <= 'z' || name[0] >= 'A' && name[0] <= 'Z') ||
		strings.ContainsFunc(name, func(r rune) bool { return r < 32 || r == 127 }) {
		return ""
	}
	return name
}

func (index graphResourceIndex) checkFlowDirectories(flow object) []object {
	start := findObject(items(flow["nodes"]), "type", "START")
	var ordered []string
	entries := map[string][]string{}
	fail := func(id, message string) object {
		issue := validationIssue(flow, start, "start.sources."+id+".repositoryId", message)
		issue["severity"] = "ERROR"
		return issue
	}
	for _, raw := range items(at(start, "start", "sources")) {
		source := obj(raw)
		row := index["REPOSITORY"][field(source, "repositoryId")]
		dir := graphSourceDirectory(field(row, "clone_url"))
		if dir == "" {
			return []object{fail(field(source, "id"), "无法生成安全的检出目录")}
		}
		if len(entries[dir]) == 0 {
			ordered = append(ordered, dir)
		}
		entries[dir] = append(entries[dir], field(source, "id"))
	}
	var issues []object
	for _, directory := range ordered {
		if len(entries[directory]) < 2 {
			continue
		}
		for _, id := range entries[directory] {
			issues = append(issues, fail(id, "源码目录「"+directory+"」重名，请选择不同的仓库"))
		}
	}
	return issues
}
