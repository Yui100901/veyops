package control

import (
	"fmt"
	"slices"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/google/uuid"
)

func (q *request) firstGraphRelease() (any, error) {
	b, err := q.body("expectedRevision", "repositoryId", "ref", "serviceId", "artifactDefinitionId", "wholeWorkspace", "serverIds", "buildCommand", "deployCommand", "dockerfilePath")
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"repositoryId", "serviceId", "artifactDefinitionId"} {
		if b[k] != nil && !agentPolicyID(field(b, k)) {
			return nil, reject(400, "资源标识无效")
		}
	}
	if b["ref"] != nil {
		ref := obj(b["ref"])
		if !known(ref, "kind", "value") || !slices.Contains([]string{"BRANCH", "TAG", "COMMIT"}, field(ref, "kind")) || !stringField(ref, "value", 1, 255, false) || b["repositoryId"] == nil {
			return nil, reject(400, "请选择仓库并指定有效的 Git 引用")
		}
	}
	if b["wholeWorkspace"] != nil {
		if _, ok := b["wholeWorkspace"].(bool); !ok {
			return nil, reject(400, "工作区选项无效")
		}
	}
	if b["serverIds"] != nil {
		if _, err := fileIDs(b["serverIds"], true); err != nil {
			return nil, err
		}
		for _, id := range items(b["serverIds"]) {
			if !agentPolicyID(id.(string)) {
				return nil, reject(400, "服务器标识无效")
			}
		}
	}
	for _, k := range []string{"buildCommand", "deployCommand", "dockerfilePath"} {
		limit := 65536
		if k == "dockerfilePath" {
			limit = 300
		}
		if !stringField(b, k, 0, limit, true) {
			return nil, reject(400, "首次发布配置无效")
		}
		if k != "dockerfilePath" && secretAssignment.MatchString(field(b, k)) {
			return nil, reject(400, "节点配置包含明文凭据，请移除敏感值")
		}
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	project := q.graphProject()
	if _, err = q.exec("update projects set updated_at=updated_at where id=? and deleted_at is null", project); err != nil {
		return nil, err
	}
	row, err := q.graphRow()
	if err != nil {
		return nil, err
	}
	if err = checkGraphRevision(row, b); err != nil {
		return nil, err
	}
	def, err := parseObject(row["draft_json"])
	if err != nil {
		return nil, err
	}
	graphdraft.PresentStored(def)
	roles, ok := graphdraft.FirstReleaseRoles(def)
	if !ok || row["publishedVersion"] != nil {
		return nil, reject(409, "当前草稿已经配置，请在各节点继续编辑")
	}
	for _, scope := range []struct{ key, query string }{
		{"repositoryId", "select exists(select 1 from repositories where id=? and project_id=?)"},
		{"serviceId", "select exists(select 1 from services where id=? and project_id=? and archived_at is null)"},
	} {
		if id := field(b, scope.key); id != "" {
			var exists bool
			if err = q.row(scope.query, id, project).Scan(&exists); err != nil {
				return nil, err
			}
			if !exists {
				return nil, reject(400, "所选资源不属于当前项目")
			}
		}
	}
	artifact := field(b, "artifactDefinitionId")
	kind := ""
	if b["wholeWorkspace"] == true {
		if artifact != "" {
			return nil, reject(400, "请选择已有主产物或创建整工作区产物")
		}
		rows, err := q.rows("select slug from project_artifact_definitions where project_id=?", project)
		if err != nil {
			return nil, err
		}
		used := map[string]bool{}
		for _, r := range rows {
			used[field(r, "slug")] = true
		}
		slug := "workspace"
		for i := 2; used[slug]; i++ {
			slug = fmt.Sprintf("workspace-%d", i)
		}
		artifact, kind = uuid.NewString(), "DIRECTORY"
		if err = q.insertDefinition(project, artifact, object{"name": "整个工作区", "slug": slug, "kind": kind, "relativePath": "."}, []string{}); err != nil {
			return nil, err
		}
	} else if artifact != "" {
		rows, err := q.definitionViews(project, artifact)
		if err != nil {
			return nil, err
		}
		kind = field(rows[0], "kind")
		ids := rows[0]["serviceIds"].([]string)
		if service := field(b, "serviceId"); service != "" && len(ids) > 0 && !slices.Contains(ids, service) {
			return nil, reject(409, "该产物未关联此项目服务")
		}
	}
	if field(b, "dockerfilePath") != "" && kind != "DOCKER_IMAGE" {
		return nil, reject(400, "Dockerfile 构建需要 Docker 镜像产物")
	}
	canvas := obj(def["canvas"])
	applyFirstGraphRelease(canvas, roles, b, artifact, kind)
	if issues := q.stepIssues(canvas, false); len(issues) > 0 {
		return nil, graphCandidateRejected(issues[0])
	}
	def, err = graphdraft.Compile(canvas, false)
	if err != nil {
		return nil, graphIssue(err)
	}
	rev := row["revision"].(int64) + 1
	row["revision"], row["draft_json"] = rev, encode(def)
	if _, err = q.exec("update execution_graphs set revision=?,draft_json=?,updated_at=? where id=?", rev, row["draft_json"], now(), row["id"]); err != nil {
		return nil, err
	}
	if err = q.audit("execution_graph.first_release", "execution_graph", row["id"], object{"projectId": project, "revision": rev}); err != nil {
		return nil, err
	}
	return presentDraft(row)
}

func applyFirstGraphRelease(canvas object, roles graphdraft.FirstReleaseNodes, b object, artifact, kind string) {
	section := func(n object, k string) object {
		m := obj(n[k])
		if m == nil {
			m = object{}
			n[k] = m
		}
		return m
	}
	set := func(n object, k, source string) {
		delete(n, k)
		if b[source] != nil {
			n[k] = b[source]
		}
	}
	for _, v := range items(canvas["nodes"]) {
		n := obj(v)
		switch id := field(n, "id"); id {
		case roles.BuildOnly, roles.DeployOnly, roles.Delivery:
			start := section(n, "start")
			if id == roles.BuildOnly {
				start["workspaceRebuild"] = true
			}
			if b["serverIds"] != nil {
				start["execution"] = object{"serverIds": b["serverIds"]}
			}
			if id != roles.DeployOnly && b["repositoryId"] != nil {
				source := object{"id": "source", "repositoryId": b["repositoryId"]}
				if old := items(start["sources"]); len(old) > 0 && at(old[0], "id") != nil {
					source["id"] = at(old[0], "id")
				}
				set(source, "ref", "ref")
				start["sources"] = []any{source}
			}
			if id != roles.BuildOnly {
				if b["serviceId"] != nil {
					start["release"] = object{"serviceId": b["serviceId"]}
				}
				links := []any{}
				if artifact != "" {
					from := "CURRENT"
					if id == roles.DeployOnly {
						from = "RUN_PARAMETER"
					}
					links = append(links, object{"artifactDefinitionId": artifact, "source": from})
				}
				start["artifacts"] = links
			}
		case roles.BuildEnd, roles.DeliveryEnd:
			registered := []any{}
			if artifact != "" {
				item := object{"artifactDefinitionId": artifact}
				if kind == "DOCKER_IMAGE" && field(b, "dockerfilePath") != "" {
					item["buildNodeId"] = roles.Build
				}
				registered = append(registered, item)
			}
			section(n, "finish")["artifacts"] = registered
		case roles.Build:
			build := section(n, "build")
			set(build, "buildCommand", "buildCommand")
			delete(build, "dockerfilePath")
			if kind == "DOCKER_IMAGE" {
				set(build, "dockerfilePath", "dockerfilePath")
			}
		case roles.Deploy:
			set(section(n, "shell"), "command", "deployCommand")
		}
	}
}
