package control

import (
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) workspaceLinkRoutes(r chi.Router) {
	const base = "projects/{project}/workspace/resources"
	a.direct(r, "GET", base, 200, signed, signedSnapshot((*request).projectLinks))
	a.route(r, "POST", base, 201, operator, (*request).linkResource)
	a.direct(r, "POST", base+"/{link}/preview-unlink", 200, operator, readSnapshot(operator, (*request).unlinkResource))
	a.route(r, "POST", base+"/{link}/unlink", 200, operator, (*request).unlinkResource)
}

func (q *request) projectLinkID(project string, ref resourceRef) (string, error) {
	var id string
	e := q.row("select coalesce((select id from project_resource_links where project_id=? and target_kind=? and target_id=?),'')", project, ref.Kind, ref.ID).Scan(&id)
	return id, e
}

// A link is an inventory reference. It never expands the caller's access.
func (q *request) ensureProjectLink(project string, ref resourceRef, source string) (string, error) {
	if _, err := q.exec(`insert into project_resource_links(id,project_id,target_kind,target_id,target_version,source,created_by,created_at)
 values(?,?,?,?,?,?,?,?) on conflict(project_id,target_kind,target_id) do nothing`, uuid.NewString(), project, ref.Kind, ref.ID, ref.Version, source, q.user.ID, now()); err != nil {
		return "", err
	}
	return q.projectLinkID(project, ref)
}

func (q *request) linkResource() (any, error) {
	project := q.graphProject()
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	if e := q.project(project); e != nil {
		return nil, e
	}
	o, e := q.nodeBody("ref")
	if e != nil {
		return nil, e
	}
	ref, e := parseResourceRef(o["ref"])
	if e != nil {
		return nil, e
	}
	items, e := q.resolveRefs([]resourceRef{ref})
	if e != nil {
		return nil, e
	}
	if items[0].Status != "AVAILABLE" {
		return nil, reject(409, "资源不可用或版本已变更")
	}
	id, e := q.ensureProjectLink(project, ref, "MANUAL")
	if e != nil {
		return nil, e
	}
	return object{"id": id, "item": items[0]}, q.audit("project.resource.link", "project-link", id, object{"projectId": project, "ref": ref})
}

func (q *request) projectLinks() (any, error) {
	project := q.graphProject()
	if e := q.project(project); e != nil {
		return nil, e
	}
	rows, e := q.rows(`select l.id,l.target_kind,l.target_id,l.target_version,l.source,l.created_at as "createdAt",u.username as "createdBy",
 (select count(*) from project_resource_grants g where g.project_id=l.project_id and g.target_kind=l.target_kind and g.target_id=l.target_id and g.status<>'REVOKED') as "grants",
 (select count(*) from project_resource_links o where o.project_id<>l.project_id and o.target_kind=l.target_kind and o.target_id=l.target_id) as "otherProjects"
 from project_resource_links l left join users u on u.id=l.created_by where l.project_id=? order by l.created_at desc,l.id`, project)
	if e != nil {
		return nil, e
	}
	refs := make([]resourceRef, len(rows))
	for i, r := range rows {
		refs[i] = newResourceRef(field(r, "target_kind"), field(r, "target_id"))
		refs[i].Version = r["target_version"].(int64)
	}
	resolved, e := q.resolveRefs(refs)
	if e != nil {
		return nil, e
	}
	list := make([]object, 0, len(rows))
	for i, r := range rows {
		item := selectFields(r, "id", "source", "createdBy", "createdAt", "grants", "otherProjects")
		item["item"] = resolved[i]
		list = append(list, item)
	}
	return object{"items": list}, nil
}

func (q *request) unlinkResource() (any, error) {
	project, id := q.graphProject(), chi.URLParam(q.Request, "link")
	preview := strings.HasSuffix(q.URL.Path, "/preview-unlink")
	if !preview {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
	}
	if e := q.project(project); e != nil {
		return nil, e
	}
	o, e := q.nodeBody("expectedImpact")
	if e != nil {
		return nil, e
	}
	rows, e := q.rows("select target_kind,target_id,target_version from project_resource_links where project_id=? and id=?", project, id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "此项目未引用该资源")
	}
	ref := newResourceRef(field(rows[0], "target_kind"), field(rows[0], "target_id"))
	ref.Version = rows[0]["target_version"].(int64)
	grants, e := q.rows(`select g.id,g.purpose,g.status,g.revision,u.username,g.capability_id as "capabilityId",g.capability_version as "capabilityVersion"
 from project_resource_grants g join users u on u.id=g.subject_id
 where g.project_id=? and g.target_kind=? and g.target_id=? and g.status<>'REVOKED' order by g.id`, project, ref.Kind, ref.ID)
	if e != nil {
		return nil, e
	}
	var others int
	if e = q.row("select count(*) from project_resource_links where project_id<>? and target_kind=? and target_id=?", project, ref.Kind, ref.ID).Scan(&others); e != nil {
		return nil, e
	}
	stamp := selectionHash([]any{project, id, ref, q.user.ID, grants})
	if preview {
		return object{"id": id, "ref": ref, "grants": grants, "otherProjects": others, "impact": stamp, "canUnlink": len(grants) == 0 || q.user.Role == "ADMIN"}, nil
	}
	if len(grants) > 0 && q.user.Role != "ADMIN" {
		return nil, grantDenied()
	}
	if o["expectedImpact"] != stamp {
		return nil, reject(409, "引用或授权已变化，请重新预览解除影响")
	}
	for _, g := range grants {
		if _, e = q.exec("update project_resource_grants set status='REVOKED',revision=revision+1,updated_at=? where project_id=? and id=? and revision=?", now(), project, g["id"], g["revision"]); e != nil {
			return nil, e
		}
		if e = q.audit("project.grant.revoke", "project-grant", field(g, "id"), object{"projectId": project, "linkId": id, "previousRevision": g["revision"]}); e != nil {
			return nil, e
		}
	}
	if _, e = q.exec("delete from project_resource_links where id=? and project_id=?", id, project); e != nil {
		return nil, e
	}
	return object{"id": id, "revoked": len(grants)}, q.audit("project.resource.unlink", "project-link", id, object{"projectId": project, "ref": ref, "revoked": len(grants)})
}
