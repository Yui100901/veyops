package control

import (
	"errors"
	"slices"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

type querySource struct {
	Grant                                         *projectGrant
	Node, Kind, Field, Level, Contains, Aggregate string
	Window, Limit, Age                            int
	FieldDef                                      nodeField
}

func (s querySource) scope() object {
	return object{"nodeId": s.Node, "capability": s.Grant.Capability, "grantId": s.Grant.ID, "revision": s.Grant.Revision, "field": s.Field, "kind": s.Kind}
}
func (q *request) observationSource(project string, n object) (querySource, error) {
	cfg := obj(n["resourceQuery"])
	s := querySource{Kind: field(n, "type"), Node: field(cfg, "nodeId"), Field: field(cfg, "field"), Level: field(cfg, "level"), Contains: field(cfg, "contains"), Aggregate: field(cfg, "aggregate"), Window: nodeInt(cfg["windowSeconds"]), Limit: nodeInt(cfg["limit"]), Age: nodeInt(cfg["maxAgeSeconds"])}
	bad := reject(400, "请检查查询类型、字段、时间窗和条数上限")
	purpose := "READ"
	switch s.Kind {
	case "QUERY_LOGS":
		purpose = "LOG"
		if !q.api.Plan.Has("logs") || !known(cfg, "grantId", "nodeId", "level", "contains", "windowSeconds", "limit") || s.Level != "" && !validLogLevel(s.Level) || sensitiveDeviceValues(object{"filter": s.Contains}, "") {
			return s, bad
		}
	case "READ_PROPERTY":
		if !q.api.Plan.Has("telemetry") || !known(cfg, "grantId", "nodeId", "field", "maxAgeSeconds") {
			return s, bad
		}
	case "QUERY_METRIC":
		if !q.api.Plan.Has("telemetry") || !known(cfg, "grantId", "nodeId", "field", "windowSeconds", "limit", "aggregate") || !slices.Contains([]string{"MIN", "MAX", "LAST", "AVG"}, s.Aggregate) {
			return s, bad
		}
	default:
		return s, bad
	}
	if s.Kind != "READ_PROPERTY" && (s.Window < 1 || s.Window > 86400 || s.Limit < 1 || s.Limit > 100) {
		return s, bad
	}
	g, e := q.grantFor(project, field(cfg, "grantId"), q.user.ID, purpose)
	if e != nil || !slices.Contains(g.Targets, s.Node) {
		return s, grantDenied()
	}
	c, e := q.nodeCapability(g.Capability.ID, g.Capability.Version)
	if e != nil || c.Direction != "REPORT" {
		return s, grantDenied()
	}
	s.Grant = g
	if purpose == "LOG" {
		return s, nil
	}
	typ := resourceFieldKind(c.Fields, s.Field)
	if typ == "" || !slices.Contains(g.Fields, s.Field) || s.Kind == "QUERY_METRIC" && typ != "NUMBER" {
		return s, grantDenied()
	}
	for _, f := range c.Fields {
		if f.Key == s.Field {
			s.FieldDef = f
		}
	}
	return s, nil
}

func (q *request) queryCatalog(project string) ([]object, error) {
	result := []object{}
	if !q.api.Plan.Has("telemetry") && !q.api.Plan.Has("logs") {
		return result, nil
	}
	grants, e := q.grants(project, "")
	if e != nil {
		return nil, e
	}
	others, names, e := q.signalAudience(grants)
	if e != nil {
		return nil, e
	}
	for _, g := range grants {
		if g.Subject != q.user.ID || !(g.Purpose == "READ" && q.api.Plan.Has("telemetry") || g.Purpose == "LOG" && q.api.Plan.Has("logs")) || len(g.Targets) == 0 || q.liveGrant(g) != nil {
			continue
		}
		c, e := q.nodeCapability(g.Capability.ID, g.Capability.Version)
		if e != nil {
			return nil, e
		}
		if c.Direction != "REPORT" {
			continue
		}
		fs := []object{}
		for _, f := range c.Fields {
			if slices.Contains(g.Fields, f.Key) && resourceFieldKind(c.Fields, f.Key) != "" {
				fs = append(fs, object{"key": f.Key, "label": f.Label, "type": f.Type, "unit": f.Unit})
			}
		}
		if g.Purpose == "READ" && len(fs) == 0 {
			continue
		}
		nodes, e := q.rows("select id,name from nodes where id in ("+q.listParam()+") order by name,id", encode(g.Targets))
		if e != nil {
			return nil, e
		}
		result = append(result, object{"grantId": g.ID, "name": g.Name, "purpose": g.Purpose, "capability": g.Capability, "nodes": nodes, "fields": fs, "audience": audienceFor(g, others, names)})
	}
	return result, nil
}

// A sender can notify themselves or, with admin rights, a project participant
// who has a live, matching data grant. Avoid listing unrelated user accounts.
type signalRecipient struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Nodes  []string `json:"nodes"`
	Fields []string `json:"fields"`
}

func (q *request) signalAudience(grants []projectGrant) ([]projectGrant, map[string]string, error) {
	var available []projectGrant
	names := map[string]string{q.user.ID: "当前执行人"}
	if q.user.Role != "ADMIN" || q.user.Restricted || !q.api.Plan.Has("notifications") {
		return nil, names, nil
	}
	ids := []string{}
	for _, g := range grants {
		if g.Subject == q.user.ID || g.Status != "ACTIVE" || g.Purpose != "READ" && g.Purpose != "LOG" || len(g.Targets) == 0 || q.liveGrant(g) != nil {
			continue
		}
		available = append(available, g)
		ids = append(ids, g.Subject)
	}
	if len(ids) > 0 {
		rows, e := q.rows(`select id,username from users u where id in (`+q.listParam()+`) and status='ACTIVE' and not exists(select 1 from system_settings s where s.key=?||u.id) order by username,id`, encode(ids), resourceUserPrefix)
		if e != nil {
			return nil, nil, e
		}
		for _, row := range rows {
			names[field(row, "id")] = field(row, "username")
		}
	}
	return available, names, nil
}

func audienceFor(base projectGrant, others []projectGrant, names map[string]string) []signalRecipient {
	people := []signalRecipient{{base.Subject, names[base.Subject], base.Targets, base.Fields}}
	for _, g := range others {
		if g.Purpose != base.Purpose || g.Capability != base.Capability || names[g.Subject] == "" {
			continue
		}
		p := signalRecipient{ID: g.Subject, Name: names[g.Subject]}
		for _, id := range g.Targets {
			if slices.Contains(base.Targets, id) {
				p.Nodes = append(p.Nodes, id)
			}
		}
		for _, f := range g.Fields {
			if slices.Contains(base.Fields, f) {
				p.Fields = append(p.Fields, f)
			}
		}
		if len(p.Nodes) > 0 && (base.Purpose == "LOG" || len(p.Fields) > 0) {
			people = append(people, p)
		}
	}
	return people
}

func (q *request) signalRecipients(project string, s querySource, cfg object) ([]string, error) {
	if !q.api.Plan.Has("notifications") || !flowsteps.PublicKey(field(cfg, "ruleKey")) || sensitiveDeviceValues(object{"title": cfg["title"]}, "") {
		return nil, grantDenied()
	}
	if cfg["recipientIds"] == nil {
		return []string{q.user.ID}, nil
	}
	var chosen []string
	if nodeDecode(cfg["recipientIds"], &chosen) != nil || len(chosen) == 0 || len(chosen) > 10 || len(distinct(chosen)) != len(chosen) {
		return nil, grantDenied()
	}
	grants, e := q.grants(project, "")
	if e != nil {
		return nil, e
	}
	others, names, e := q.signalAudience(grants)
	if e != nil {
		return nil, e
	}
	people := audienceFor(*s.Grant, others, names)
	for _, id := range chosen {
		if !slices.ContainsFunc(people, func(p signalRecipient) bool {
			return p.ID == id && slices.Contains(p.Nodes, s.Node) && (s.Field == "" || slices.Contains(p.Fields, s.Field))
		}) {
			return nil, grantDenied()
		}
	}
	return chosen, nil
}

func (q *request) observationPins(in graphStart, flow object, authoring bool) (object, error) {
	pins := object{}
	for _, raw := range items(flow["nodes"]) {
		n := obj(raw)
		step, _ := flowsteps.Resolve(n, nil)
		if step.Editor != "QUERY" && step.Editor != "SIGNAL" {
			continue
		}
		query, fieldID := n, "resourceQuery"
		cfg := obj(n["resourceSignal"])
		if step.Editor == "SIGNAL" {
			query = findObject(items(flow["nodes"]), "id", cfg["queryId"])
			fieldID = "resourceSignal"
		}
		if authoring && sceneRoleID(query) != "" {
			continue
		}
		query, e := in.scene.query(query, q.user.ID)
		if e != nil {
			return nil, e
		}
		s, e := q.observationSource(in.project, query)
		if e == nil && step.Editor == "SIGNAL" {
			_, e = q.signalRecipients(in.project, s, cfg)
		}
		if e != nil {
			var issue *problem
			if !errors.As(e, &issue) {
				return nil, e
			}
			return nil, &problem{status: issue.status, message: issue.message, planIssue: object{"code": "CONFIGURATION", "nodeId": n["id"], "fieldId": fieldID, "flowId": in.flowID, "message": issue.message}}
		}
		pin := object{"source": step.Editor, "digest": tokenHash(encode(s.scope()))}
		if in.scene != nil {
			pin["scene"] = in.scene.pin
			pin["scope"] = s.scope()
		}
		pins[field(n, "id")] = pin
	}
	return pins, nil
}
