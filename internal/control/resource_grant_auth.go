package control

import (
	"slices"

	"github.com/go-chi/chi/v5"
)

type permitProof struct {
	ID        string `json:"id"`
	Revision  int64  `json:"revision"`
	Project   string `json:"projectId"`
	Publisher string `json:"publisherId"`
	Subject   string `json:"subjectId"`
	Source    string `json:"source"`
	Rule      string `json:"ruleId,omitempty"`
	Entry     string `json:"entryId,omitempty"`
}

func (g *projectGrant) proof(source string) *permitProof {
	if g == nil {
		return nil
	}
	return &permitProof{g.ID, g.Revision, g.Project, g.Publisher, g.Subject, source, g.Rule, g.Entry}
}
func (q *request) liveGrant(g projectGrant) error {
	return q.verifyGrant(g, q.api.Plan.Has)
}
func (q *request) verifyGrant(g projectGrant, has func(string) bool) error {
	if g.Status != "ACTIVE" || !has(g.Ref.Module) || (g.Purpose == "AUTOMATE" || g.Purpose == "CONTROL") && !has("actions") || g.Purpose == "LOG" && !has("logs") || g.Purpose == "SUBSCRIBE" && !has("events") {
		return grantDenied()
	}
	user, rev, e := q.grantActor(g.Project, g.Subject)
	if e != nil || user.Role != g.Role || g.ScopeRevision != rev {
		return grantDenied()
	}
	if g.Approver != "" {
		u, _, err := q.grantActor(g.Project, g.Approver)
		if err != nil || u.Role == "VIEWER" || u.ID == user.ID || u.ID == g.Publisher {
			return grantDenied()
		}
	}
	switch g.Ref.Kind {
	case "NODE_GROUP":
		group, e := q.nodeGroup(g.Ref.ID, false)
		if e != nil || group.MemberRevision != g.MemberRevision || !slices.Equal(group.NodeIDs, g.Targets) || g.Ref.Version != 0 && group.Revision != g.Ref.Version {
			return grantDenied()
		}
	case "NODE":
		var n int
		if e = q.row("select count(*) from nodes where id=? and state<>'REMOVED' and (revision=? or ?=0)", g.Ref.ID, g.Ref.Version, g.Ref.Version).Scan(&n); e != nil || n != 1 {
			return grantDenied()
		}
	default:
		return nil
	}
	var matches int
	e = q.row(`select count(*) from node_bindings b join node_capabilities c on c.id=b.capability_id and c.version=b.capability_version
 join nodes n on n.id=b.node_id where b.enabled=1 and n.state<>'REMOVED' and b.capability_id=? and b.capability_version=?
 and b.node_id in (`+q.listParam()+`) and c.state='PUBLISHED' and c.builtin=0`, g.Capability.ID, g.Capability.Version, encode(g.Targets)).Scan(&matches)
	if e != nil || matches != len(g.Targets) || matches == 0 {
		return grantDenied()
	}
	return nil
}
func (q *request) grantFor(project, id, actor, purpose string) (*projectGrant, error) {
	grants, e := q.grants(project, id)
	if e != nil {
		return nil, e
	}
	if id == "" || len(grants) != 1 || grants[0].Subject != actor || grants[0].Purpose != purpose {
		return nil, grantDenied()
	}
	g := grants[0]
	if err := q.liveGrant(g); err != nil {
		return nil, err
	}
	return &g, nil
}

// Callers provide only the ID of a permit. The project, actor, entry and
// source are derived from the authenticated request or a trusted rule.
func (q *request) restorePermit(proof *permitProof) error {
	if proof == nil {
		if q.user.Restricted {
			return grantDenied()
		}
		return nil
	}
	if q.user.ID != proof.Subject {
		return grantDenied()
	}
	purpose := "CONTROL"
	switch proof.Source {
	case "MANUAL", "FLOW", "API", "OPERATION":
	case "RULE":
		purpose = "AUTOMATE"
	default:
		return grantDenied()
	}
	g, err := q.grantFor(proof.Project, proof.ID, q.user.ID, purpose)
	if err != nil || *proof != *g.proof(proof.Source) {
		return grantDenied()
	}
	q.grant = g
	q.grantSource = proof.Source
	return nil
}

func (q *request) checkGrantIntent(v nodeActionIntent) error {
	g := q.grant
	if g == nil {
		if q.user.Restricted {
			return grantDenied()
		}
		return nil
	}
	if e := q.liveGrant(*g); e != nil {
		return e
	}
	if g.Subject != q.user.ID || v.Capability != g.Capability || g.Purpose != "CONTROL" && g.Purpose != "AUTOMATE" || g.Purpose == "AUTOMATE" && q.grantSource != "RULE" {
		return grantDenied()
	}
	if v.RetryOf != "" {
		for _, id := range v.RetryIDs {
			if !slices.Contains(g.Targets, id) {
				return grantDenied()
			}
		}
	} else if v.Dynamic != nil {
		// A dynamic plan may only narrow an already approved, frozen group.
		if g.Ref.Kind != "NODE_GROUP" || g.Ref.ID != v.Dynamic.GroupID {
			return grantDenied()
		}
	} else if g.Ref.Kind == "NODE" && g.Ref.ID != v.NodeID || g.Ref.Kind == "NODE_GROUP" && g.Ref.ID != v.GroupID {
		return grantDenied()
	}
	if !g.allowsParameters(v.Parameters) {
		return grantDenied()
	}
	return nil
}
func permitAction(f action) action {
	return func(req *request) (any, error) {
		if !req.api.Plan.Has("actions") {
			return nil, grantDenied()
		}
		project, id := chi.URLParam(req.Request, "projectId"), chi.URLParam(req.Request, "grantId")
		g, err := req.grantFor(project, id, req.user.ID, "CONTROL")
		if err != nil {
			return nil, err
		}
		req.grant = g
		req.grantSource = "MANUAL"
		return f(req)
	}
}
func (q *request) checkTaskGrant(id string) error {
	var count int
	var err error
	if q.grant != nil {
		err = q.row("select count(*) from project_grant_usage where task_id=? and grant_id=? and grant_revision=? and subject_id=? and source=?", id, q.grant.ID, q.grant.Revision, q.user.ID, q.grantSource).Scan(&count)
		if err == nil && count != 1 {
			return grantDenied()
		}
	} else {
		err = q.row("select count(*) from project_grant_usage where task_id=?", id).Scan(&count)
		if err == nil && count != 0 {
			return grantDenied()
		}
	}
	return err
}

// A persisted rule supplies these identifiers. Ingress payloads and runtime
// variables never participate in choosing the subject or the entry.
func (q *request) rulePermit(project, id, rule, entry string, revision int64) (*request, error) {
	gs, e := q.grants(project, id)
	if e != nil {
		return nil, e
	}
	if id == "" || len(gs) != 1 {
		return nil, grantDenied()
	}
	g := gs[0]
	if g.Purpose != "AUTOMATE" || rule == "" || entry == "" || g.Rule != rule || g.Entry != entry || g.Revision != revision {
		return nil, grantDenied()
	}
	scoped := *q
	scoped.user, _, e = q.grantActor(project, g.Subject)
	if e != nil {
		return nil, e
	}
	if e = scoped.restorePermit(g.proof("RULE")); e != nil {
		return nil, e
	}
	return &scoped, nil
}
