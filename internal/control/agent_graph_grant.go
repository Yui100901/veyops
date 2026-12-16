package control

import "slices"

type graphGrant struct {
	key, directory string
	slugs          map[string]string
	kinds          map[string]string
	names          map[string]string
	serverNames    map[string]string
	resources      graphResourceIndex
}

// An ID may refer to a candidate the model just proposed. Adoption must
// still fail with 409. Only the read-only draft tool can ask for correction.
var errUnregisteredBinding = reject(409, "关联资源不可用或已变化，请重新生成草稿")

// Resolve all IDs against the current owner and policy on both sides of the
// human review. Only a digest of endpoint and credential identity leaves Go.
func (q *request) agentGraphGrant(project string, c ownedConversation, b object, scopes map[string]proposalScope) (graphGrant, error) {
	return q.graphGrantForDraft(project, c, b, scopes, nil)
}

// Only draft creation may discover an existing definition by slug. The saved
// binding records its exact ID. Adoption authorizes those IDs again and must
// never re-resolve a replacement with the same slug.
func (q *request) graphGrantForDraft(project string, c ownedConversation, b object, scopes map[string]proposalScope, candidates []draftArtifact) (graphGrant, error) {
	g := graphGrant{resources: graphResourceIndex{"ARTIFACT_DEFINITION": {}, "REPOSITORY": {}, "SERVICE": {}, "ARTIFACT": {}}, slugs: map[string]string{}, kinds: map[string]string{}, names: map[string]string{}}
	denied := reject(403, "该执行链超出当前项目或会话的授权范围")
	unavailable := reject(409, "关联资源不可用或已变化，请重新生成草稿")
	repo, service := field(b, "repositoryId"), field(b, "serviceId")
	if q.user.Role != "OPERATOR" && q.user.Role != "ADMIN" || project == systemProject || c.project != "" && c.project != project ||
		c.page["repositoryId"] != nil && c.page["repositoryId"] != repo ||
		c.page["serviceId"] != nil && c.page["serviceId"] != service ||
		!slices.Contains([]string{"", "REPOSITORY", "SERVICE"}, field(c.page, "kind")) {
		return g, denied
	}
	hosts, err := agentGraphIDs(b, "serverIds")
	if err != nil {
		return g, err
	}
	sets, err := agentGraphIDs(b, "environmentSetIds")
	if err != nil {
		return g, err
	}
	artifacts, err := agentGraphIDs(b, "artifactIds")
	if err != nil {
		return g, err
	}
	repos := []string{}
	if repo != "" {
		repos = append(repos, repo)
	}
	extra, err := agentGraphIDs(b, "otherRepositories")
	if err != nil {
		return g, err
	}
	otherServices, err := agentGraphIDs(b, "otherServices")
	if err != nil {
		return g, err
	}
	if c.page["repositoryId"] != nil && len(extra) > 0 {
		return g, denied
	}
	if c.page["serviceId"] != nil && slices.ContainsFunc(otherServices, func(id string) bool { return id != service }) {
		return g, denied
	}
	repos = append(repos, extra...)
	actions := []string{draftGraphTool, "get_project"}
	if len(sets)+len(artifacts) > 0 {
		actions = append(actions, "list_project_resources")
	}
	if len(hosts) > 0 {
		actions = append(actions, "list_servers")
	}
	for _, action := range actions {
		if err := checkToolScope(scopes, action, project, hosts, repos); err != nil {
			return g, err
		}
	}
	if err := q.project(project); err != nil {
		return g, err
	}
	targets, err := q.sshTargets(hosts)
	if err != nil {
		return g, err
	}
	g.serverNames = make(map[string]string, len(targets))
	for _, target := range targets {
		g.serverNames[target.ID] = target.Name
	}
	snapshot := object{"project": project, "targets": targets}
	other := []object{}
	for _, repo := range repos {
		rows, err := q.rows(`select r.id,r.name,r.clone_url,r.default_branch,r.updated_at,r.credential_id,c.nonce,c.status
            from repositories r left join credentials c on c.id=r.credential_id
            where r.id=? and r.project_id=? and r.archived_at is null`, repo, project)
		if err != nil {
			return g, err
		}
		if len(rows) != 1 || rows[0]["credential_id"] != nil && rows[0]["status"] != "ACTIVE" {
			return g, unavailable
		}
		g.resources["REPOSITORY"][repo] = rows[0]
		dir := graphCheckoutDirectory(field(rows[0], "clone_url"))
		if dir == "" {
			return g, unavailable
		}
		if g.directory == "" {
			g.directory = dir
			snapshot["repository"] = rows[0]
		} else {
			other = append(other, rows[0])
		}
	}
	if len(other) > 0 {
		snapshot["otherRepositories"] = other
	}
	if len(otherServices) > 0 {
		rows, err := q.rows("select id,revision,runtime_name from services where project_id=? and archived_at is null and id in ("+q.listParam()+") order by id", project, encode(otherServices))
		if err != nil {
			return g, err
		}
		if len(rows) != len(otherServices) {
			return g, errUnregisteredBinding
		}
		snapshot["otherServices"] = rows
	}
	if service != "" {
		rows, err := q.rows("select id,revision,runtime_name from services where id=? and project_id=? and archived_at is null", service, project)
		if err != nil {
			return g, err
		}
		if len(rows) != 1 {
			return g, errUnregisteredBinding
		}
		snapshot["service"] = rows[0]
	}
	if len(sets) > 0 {
		rows, err := q.rows("select id,revision from project_environment_sets where project_id=? and archived_at is null and id in ("+q.listParam()+") order by id", project, encode(sets))
		if err != nil {
			return g, err
		}
		if len(rows) != len(sets) {
			return g, errUnregisteredBinding
		}
		snapshot["sets"] = rows
	}
	slugs := []string{}
	if len(candidates) != 0 && checkToolScope(scopes, "list_project_resources", project, hosts, repos) == nil {
		for _, spec := range candidates {
			slugs = append(slugs, spec.slug)
		}
	}
	if len(artifacts)+len(slugs) > 0 {
		rows, err := q.rows(`select a.id,a.name,a.slug,a.kind,a.relative_path,a.updated_at,l.service_id
            from project_artifact_definitions a left join project_artifact_definition_services l on a.id=l.artifact_definition_id
            where a.project_id=? and (a.id in (`+q.listParam()+") or a.slug in ("+q.listParam()+")) order by a.id,l.service_id", project, encode(artifacts), encode(slugs))
		if err != nil {
			return g, err
		}
		for _, r := range rows {
			id := field(r, "id")
			def := g.resources["ARTIFACT_DEFINITION"][id]
			if def == nil {
				def = selectFields(r, "id", "name", "kind", "slug", "relative_path")
				g.resources["ARTIFACT_DEFINITION"][id] = def
			}
			if r["service_id"] != nil {
				def["serviceIds"] = append(items(def["serviceIds"]), r["service_id"])
			}
			// Keep the original receipt digest. Changes to the display
			// name are already tracked by updated_at.
			delete(r, "name")
			g.kinds[id] = field(r, "kind")
			g.slugs[field(r, "slug")] = id
			g.names[id] = field(r, "slug")
		}
		for _, spec := range candidates {
			id := g.slugs[spec.slug]
			if id == "" {
				continue
			}
			if slices.Contains(artifacts, id) {
				return g, draftInputHint("newArtifacts 的 slug 与本次选择的产物重复，请仅登记一次。")
			}
			existing := g.resources["ARTIFACT_DEFINITION"][id]
			if existing["name"] != spec.name || existing["kind"] != spec.kind || existing["relative_path"] != spec.relative {
				return g, draftInputHint("产物标识与已有定义冲突。请用 list_project_resources 核对名称、类型和路径。复用输出填 artifactIds，消费历史版本填 artifactInputs，新产物请另选标识。")
			}
			artifacts = append(artifacts, id)
			b["artifactIds"] = append(items(b["artifactIds"]), id)
		}
		if len(g.kinds) != len(artifacts) {
			return g, errUnregisteredBinding
		}
		if len(artifacts) > 0 {
			snapshot["artifacts"] = rows
		}
	}
	if err := q.bindDraftInputs(project, c, b, snapshot, scopes); err != nil {
		return g, err
	}
	g.key = selectionHash(snapshot)
	return g, nil
}
