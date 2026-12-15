package control

import "slices"

type graphGrant struct {
	key, directory string
	slugs          map[string]bool
	kinds          map[string]string
}

// An ID may refer to a candidate the model just proposed. Adoption must
// still fail with 409. Only the read-only draft tool can ask for correction.
var errUnregisteredBinding = reject(409, "关联资源不可用或已变化，请重新生成草稿")

// Resolve all IDs against the current owner and policy on both sides of the
// human review. Only a digest of endpoint and credential identity leaves Go.
func (q *request) agentGraphGrant(project string, c ownedConversation, b object, scopes map[string]proposalScope) (graphGrant, error) {
	g := graphGrant{slugs: map[string]bool{}, kinds: map[string]string{}}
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
	if repo != "" {
		rows, err := q.rows(`select r.id,r.name,r.clone_url,r.default_branch,r.updated_at,r.credential_id,c.nonce,c.status
            from repositories r left join credentials c on c.id=r.credential_id
            where r.id=? and r.project_id=? and r.archived_at is null`, repo, project)
		if err != nil {
			return g, err
		}
		if len(rows) != 1 || rows[0]["credential_id"] != nil && rows[0]["status"] != "ACTIVE" {
			return g, unavailable
		}
		g.directory = graphSourceDirectory(field(rows[0], "clone_url"))
		if g.directory == "" {
			return g, unavailable
		}
		snapshot["repository"] = rows[0]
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
			g.kinds[field(r, "id")] = field(r, "kind")
			g.slugs[field(r, "slug")] = true
		}
		if len(g.kinds) != len(artifacts) {
			return g, errUnregisteredBinding
		}
		snapshot["artifacts"] = rows
	}
	g.key = selectionHash(snapshot)
	return g, nil
}
