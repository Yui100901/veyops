package control

import "slices"

type graphGrant struct {
	key, directory string
	slugs          map[string]bool
	kinds          map[string]string
	names          map[string]string
	resources      graphResourceIndex
}

// An ID may refer to a candidate the model just proposed. Adoption must
// still fail with 409. Only the read-only draft tool can ask for correction.
var errUnregisteredBinding = reject(409, "关联资源不可用或已变化，请重新生成草稿")

// Resolve all IDs against the current owner and policy on both sides of the
// human review. Only a digest of endpoint and credential identity leaves Go.
func (q *request) agentGraphGrant(project string, c ownedConversation, b object, scopes map[string]proposalScope) (graphGrant, error) {
	g := graphGrant{resources: graphResourceIndex{"ARTIFACT_DEFINITION": {}, "REPOSITORY": {}, "SERVICE": {}, "ARTIFACT": {}}, slugs: map[string]bool{}, kinds: map[string]string{}, names: map[string]string{}}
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
	if len(artifacts) > 0 {
		rows, err := q.rows(`select a.id,a.slug,a.kind,a.relative_path,a.updated_at,l.service_id
            from project_artifact_definitions a left join project_artifact_definition_services l on a.id=l.artifact_definition_id
            where a.project_id=? and a.id in (`+q.listParam()+") order by a.id,l.service_id", project, encode(artifacts))
		if err != nil {
			return g, err
		}
		for _, r := range rows {
			id := field(r, "id")
			def := g.resources["ARTIFACT_DEFINITION"][id]
			if def == nil {
				def = selectFields(r, "id", "kind", "slug", "relative_path")
				g.resources["ARTIFACT_DEFINITION"][id] = def
			}
			if r["service_id"] != nil {
				def["serviceIds"] = append(items(def["serviceIds"]), r["service_id"])
			}
			g.kinds[field(r, "id")] = field(r, "kind")
			g.slugs[field(r, "slug")] = true
			g.names[field(r, "id")] = field(r, "slug")
		}
		if len(g.kinds) != len(artifacts) {
			return g, errUnregisteredBinding
		}
		snapshot["artifacts"] = rows
	}
	if err := q.bindDraftInputs(project, c, b, snapshot, scopes); err != nil {
		return g, err
	}
	g.key = selectionHash(snapshot)
	return g, nil
}
