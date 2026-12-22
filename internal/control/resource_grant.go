package control

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const grantBase = "projects/{projectId}/resources"
const grantPath = grantBase + "/grants"
const permitPath = grantPath + "/{grantId}"

type grantTerms struct {
	Subject    string            `json:"subjectId"`
	Ref        resourceRef       `json:"ref"`
	Purpose    string            `json:"purpose"`
	Capability nodeCapabilityRef `json:"capability"`
	// The allowlist is per field. An omitted key can never receive a value.
	Parameters map[string][]any `json:"parameters,omitempty"`
	Fields     []string         `json:"fields,omitempty"`
	Rule       string           `json:"ruleId,omitempty"`
	Entry      string           `json:"entryId,omitempty"`
	Approver   string           `json:"approverId,omitempty"`
}
type approvedScope struct {
	grantTerms
	Name           string   `json:"name"`
	Targets        []string `json:"targets"`
	MemberRevision int64    `json:"memberRevision,omitempty"`
	ScopeRevision  string   `json:"scopeRevision"`
	Role           string   `json:"role"`
}
type projectGrant struct {
	approvedScope
	ID        string `json:"id"`
	Project   string `json:"projectId"`
	Publisher string `json:"publisherId"`
	Revision  int64  `json:"revision"`
	Status    string `json:"status"`
}

func (g *projectGrant) allowsParameters(args object) bool {
	for k, v := range args {
		if !slices.ContainsFunc(g.Parameters[k], func(a any) bool { return encode(v) == encode(a) }) {
			return false
		}
	}
	return true
}
func grantDenied() error { return reject(403, "没有当前项目、范围和用途的有效授权") }

func (q *request) grantActor(project, actor string) (User, string, error) {
	var user User
	if !q.api.Plan.Has("projects") || project == systemProject {
		return user, "", grantDenied()
	}
	rows, err := q.rows(`select u.id,u.role,u.updated_at from users u join projects p on p.id=? and p.deleted_at is null
 where u.id=? and u.status='ACTIVE' and u.must_change_password=0`, project, actor)
	if err != nil {
		return user, "", err
	}
	if len(rows) != 1 {
		return user, "", grantDenied()
	}
	scope, err := q.resourceScopeFor(actor)
	if err != nil {
		return user, "", err
	}
	if scope.Restricted && !slices.Contains(scope.ProjectIDs, project) {
		return user, "", grantDenied()
	}
	user = User{ID: actor, Role: field(rows[0], "role"), Restricted: scope.Restricted}
	// An account that changed scopes or roles and later returned to the old
	// value cannot silently recover a previous action grant.
	return user, tokenHash(encode([]any{scope.Revision, rows[0]["updated_at"]})), nil
}

func (q *request) buildGrant(project string, terms grantTerms) (approvedScope, error) {
	g := approvedScope{grantTerms: terms, Targets: []string{}}
	u, rev, err := q.grantActor(project, g.Subject)
	if err != nil {
		return g, err
	}
	g.ScopeRevision, g.Role = rev, u.Role
	action := g.Purpose == "CONTROL" || g.Purpose == "AUTOMATE"
	if !action && g.Purpose != "READ" && g.Purpose != "SUBSCRIBE" && g.Purpose != "LOG" {
		return g, reject(400, "未知授权用途")
	}
	if g.Purpose == "AUTOMATE" {
		if !validText(g.Rule, 1, 128) || !validText(g.Entry, 1, 128) || strings.ContainsAny(g.Rule+g.Entry, "\x00\r\n") {
			return g, reject(400, "自动执行必须绑定规则与入口")
		}
	} else if g.Rule != "" || g.Entry != "" {
		return g, reject(400, "此授权不接受自动规则来源")
	}
	if g.Purpose == "LOG" && !q.api.Plan.Has("logs") || g.Purpose == "SUBSCRIBE" && !q.api.Plan.Has("events") || action && !q.api.Plan.Has("actions") {
		return g, grantDenied()
	}
	if action && (u.Role != "OPERATOR" && u.Role != "ADMIN" || len(g.Fields) > 0) {
		return g, grantDenied()
	}
	if !action && (len(g.Parameters) > 0 || g.Approver != "") {
		return g, grantDenied()
	}
	if g.Approver != "" {
		approver, _, e := q.grantActor(project, g.Approver)
		if e != nil || approver.Role == "VIEWER" || g.Approver == u.ID || g.Approver == q.user.ID {
			return g, reject(403, "审批人必须独立于授予人和执行主体")
		}
	}
	if g.Ref.Kind == "GATEWAY" || !q.api.Plan.Has(g.Ref.Module) {
		return g, grantDenied()
	}
	entries, err := q.resolveRefs([]resourceRef{g.Ref})
	if err != nil {
		return g, err
	}
	if entries[0].Status != "AVAILABLE" {
		return g, reject(409, "授权资源不可用或修订已变更")
	}
	g.Name = entries[0].Name
	switch g.Ref.Kind {
	case "NODE":
		g.Targets = []string{g.Ref.ID}
	case "NODE_GROUP":
		group, e := q.nodeGroup(g.Ref.ID, false)
		if e != nil {
			return g, e
		}
		if group.Composition != "SINGLE_TYPE" || len(group.NodeIDs) > 100 {
			return g, reject(409, "仅支持 1 至 100 个同类型成员组成的受控集合")
		}
		g.Targets = group.NodeIDs
		g.MemberRevision = group.MemberRevision
	default:
		if g.Purpose != "READ" || g.Capability.ID != "" || g.Capability.Version != 0 || len(g.Fields) > 0 {
			return g, grantDenied()
		}
		// Only public directory metadata is shareable for non-device resources.
		return g, nil
	}
	c, err := q.nodeCapability(g.Capability.ID, g.Capability.Version)
	if err != nil {
		return g, err
	}
	if c.State != "PUBLISHED" || c.Builtin {
		return g, grantDenied()
	}
	if action {
		if c.Direction != "ACTION" || c.Permission == "ADMIN" && u.Role != "ADMIN" || g.Ref.Kind == "NODE_GROUP" && !c.Batch ||
			g.Purpose == "AUTOMATE" && !c.Policy.Automation || c.Policy.Approval == "INDEPENDENT" && g.Approver == "" {
			return g, grantDenied()
		}
	} else if g.Purpose != "READ" && c.Direction != "REPORT" {
		return g, grantDenied()
	}
	bindings, err := q.effectiveNodeBindings(g.Targets)
	if err != nil {
		return g, err
	}
	for _, id := range g.Targets {
		b, ok := findNodeBinding(bindings[id], c.ID, c.Version)
		if !ok || !b.Enabled {
			return g, reject(409, "存在未启用该能力版本的成员")
		}
		if action {
			for k, values := range g.Parameters {
				index := slices.IndexFunc(b.Fields, func(f nodeField) bool { return f.Key == k })
				if index < 0 || len(values) == 0 || len(values) > 64 {
					return g, reject(400, "参数许可需为已定义字段的非空取值集合")
				}
				for _, v := range values {
					if !b.Fields[index].accepts(v) {
						return g, reject(400, "授权参数超出实例约束")
					}
				}
			}
			for _, f := range b.Fields {
				if (f.Required || f.Default != nil) && len(g.Parameters[f.Key]) == 0 {
					return g, reject(400, "请显式授权必填参数与默认值")
				}
			}
		} else {
			fields := b.Fields
			if c.Direction == "ACTION" {
				fields = c.Result
			}
			for _, name := range g.Fields {
				if !slices.ContainsFunc(fields, func(f nodeField) bool { return f.Key == name && f.Type != "credential" }) {
					return g, reject(400, "仅能读取已声明的非凭据字段")
				}
			}
		}
	}
	return g, nil
}

func (q *request) saveGrant() (any, error) {
	if err := q.graphLock(); err != nil {
		return nil, err
	}
	o, err := q.nodeBody("terms", "stamp", "replaceId", "expectedRevision")
	if err != nil {
		return nil, err
	}
	var terms grantTerms
	if nodeDecode(o["terms"], &terms) != nil {
		return nil, reject(400, "授权配置无效")
	}
	ref, err := parseResourceRef(at(o, "terms", "ref"))
	if err != nil {
		return nil, err
	}
	if terms.Ref != ref {
		return nil, reject(400, "请使用规范资源引用")
	}
	project := chi.URLParam(q.Request, "projectId")
	g, err := q.buildGrant(project, terms)
	if err != nil {
		return nil, err
	}
	var previous *projectGrant
	if replace := field(o, "replaceId"); replace != "" {
		gs, e := q.grants(project, replace)
		if e != nil {
			return nil, e
		}
		if len(gs) != 1 || gs[0].Status == "REVOKED" || gs[0].Subject != g.Subject {
			return nil, reject(409, "找不到可修订的原授权")
		}
		if e = nodeRevision(o, gs[0].Revision); e != nil {
			return nil, e
		}
		previous = &gs[0]
	}
	link, e := q.projectLinkID(project, g.Ref)
	if e != nil {
		return nil, e
	}
	stamp := tokenHash(encode([]any{project, q.user.ID, g, previous, link}))
	if strings.HasSuffix(q.URL.Path, "/preview") {
		return object{"stamp": stamp, "scope": g}, nil
	}
	if stamp != o["stamp"] {
		return nil, reject(409, "请重新预览授权范围")
	}
	if _, err = q.ensureProjectLink(project, g.Ref, "GRANT"); err != nil {
		return nil, err
	}
	id, at := uuid.NewString(), now()
	var approver any
	status := "ACTIVE"
	if g.Approver != "" {
		approver = g.Approver
		status = "PENDING"
	}
	_, err = q.exec(`insert into project_resource_grants(id,project_id,subject_id,publisher_id,approver_id,target_kind,target_id,purpose,capability_id,capability_version,terms_json,status,created_at,updated_at)
 values(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, project, g.Subject, q.user.ID, approver, g.Ref.Kind, g.Ref.ID, g.Purpose, g.Capability.ID, g.Capability.Version, encode(g), status, at, at)
	if err != nil {
		return nil, err
	}
	if previous != nil {
		if _, err = q.exec("update project_resource_grants set status='REVOKED',revision=revision+1,updated_at=? where id=?", at, previous.ID); err != nil {
			return nil, err
		}
		if err = q.audit("project.grant.replace", "project-grant", previous.ID, object{"replacement": id, "previousRevision": previous.Revision}); err != nil {
			return nil, err
		}
	}
	grant := projectGrant{g, id, project, q.user.ID, 1, status}
	return grant, q.audit("project.grant.create", "project-grant", id, grant.auditFields())
}
func (g projectGrant) auditFields() object {
	return object{"projectId": g.Project, "subjectId": g.Subject, "publisherId": g.Publisher, "approverId": g.Approver, "purpose": g.Purpose, "ruleId": g.Rule, "entryId": g.Entry, "ref": g.Ref, "capability": g.Capability, "count": len(g.Targets), "revision": g.Revision, "status": g.Status}
}

func (q *request) grants(project, id string) ([]projectGrant, error) {
	query := `select id,publisher_id,terms_json,status,revision from project_resource_grants where project_id=?`
	args := []any{project}
	if id != "" {
		query += " and id=?"
		args = append(args, id)
	}
	rows, e := q.rows(query+" order by created_at desc,id", args...)
	if e != nil {
		return nil, e
	}
	out := []projectGrant{}
	for _, r := range rows {
		g := projectGrant{ID: field(r, "id"), Project: project, Publisher: field(r, "publisher_id"), Status: field(r, "status"), Revision: r["revision"].(int64)}
		if e = json.Unmarshal([]byte(field(r, "terms_json")), &g.approvedScope); e != nil {
			return nil, e
		}
		out = append(out, g)
	}
	return out, nil
}
