package control

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/modules"
)

// Only these display fields are allowed to leave the server. Raw settings,
// payloads, transport addresses and credentials are never part of an impact
// response or its audit record.
type moduleItem struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Project  string `json:"projectId,omitempty"`
	Status   string `json:"status,omitempty"`
	Version  int64  `json:"version,omitempty"`
	Waiting  int64  `json:"waiting,omitempty"`
	Protocol string `json:"protocol,omitempty"`
}
type moduleImpact struct {
	Module   string         `json:"module"`
	Action   string         `json:"action"`
	Revision int64          `json:"revision"`
	Affected []string       `json:"affected"`
	Enabled  []string       `json:"enabled"`
	Counts   map[string]int `json:"counts"`
	Items    []moduleItem   `json:"items"`
	Waiting  int64          `json:"waiting"`
	Token    string         `json:"token"`
}

type impactIndex struct {
	*request
	*moduleImpact
	matched      map[string]map[string]bool
	fingerprints map[string]string
	projects     map[string]bool
	roles        map[[2]string]bool
	flows        map[flowKey]bool
	err          error
}
type flowKey struct {
	project, id string
	version     int64
}

func (q *request) moduleImpact(id, action string) (*moduleImpact, error) {
	return q.inspectModule(id, action, q.api.Plan.Revision())
}
func (q *request) inspectModule(id, action string, revision int64) (*moduleImpact, error) {
	p := q.api.Plan
	affected, enabled, e := p.Change(id, action)
	if e != nil {
		return nil, reject(409, e.Error())
	}
	out := &moduleImpact{Module: id, Action: action, Revision: revision, Affected: affected, Enabled: enabled, Counts: map[string]int{}, Items: []moduleItem{}}
	x := impactIndex{q, out, map[string]map[string]bool{}, map[string]string{}, map[string]bool{}, map[[2]string]bool{}, map[flowKey]bool{}, nil}
	x.resources()
	x.graphs()
	x.automation()
	x.work()
	for _, r := range x.list("select id,name,status from projects where deleted_at is null") {
		if x.affects("projects") || x.projects[field(r, "id")] {
			x.include("PROJECT", r)
		}
	}
	if x.err != nil {
		return nil, x.err
	}
	slices.SortFunc(out.Items, func(a, b moduleItem) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.Project, b.Project), strings.Compare(a.ID, b.ID), cmp.Compare(a.Version, b.Version))
	})
	out.Token = selectionHash([]any{q.user.ID, p.InstalledNames(), out, x.fingerprints})
	return out, nil
}
func (x *impactIndex) affects(id string) bool { return slices.Contains(x.Affected, id) }
func (x *impactIndex) list(query string, args ...any) []object {
	if x.err != nil {
		return nil
	}
	rows, e := x.rows(query, args...)
	if e != nil {
		x.err = e
		return nil
	}
	return rows
}
func (x *impactIndex) has(kind, id string) bool { return x.matched[kind][id] }
func (x *impactIndex) include(kind string, r object) {
	id, project := field(r, "id"), field(r, "project_id")
	version, _ := r["version"].(int64)
	key := encode([]any{kind, project, id, version})
	if _, ok := x.fingerprints[key]; ok {
		return
	}
	if x.matched[kind] == nil {
		x.matched[kind] = map[string]bool{}
	}
	x.matched[kind][id] = true
	if project != "" {
		x.projects[project] = true
	}
	x.fingerprints[key] = selectionHash(r)
	name := field(r, "name")
	if name == "" {
		name = id
	}
	waiting, _ := r["waiting"].(int64)
	x.Items = append(x.Items, moduleItem{kind, id, name, project, field(r, "status"), version, waiting, field(r, "protocol")})
	x.Counts[kind]++
	x.Waiting += waiting
}
func (x *impactIndex) resources() {
	direct := map[string]bool{}
	for _, r := range x.list(`select e.id,e.name,e.protocol,e.status,e.revision,k.status as credential_state,k.nonce
 from node_endpoints e left join credentials k on k.id=e.credential_id`) {
		if x.affects(strings.ToLower(field(r, "protocol"))) {
			x.include("CONNECTION", r)
		}
	}
	if x.affects("https") {
		for _, r := range x.list("select node_id,capability_id,purpose,revision,status from node_identities where status='ACTIVE'") {
			direct[field(r, "node_id")] = true
			x.fingerprints[encode([]any{"identity", r["node_id"], r["capability_id"], r["purpose"]})] = selectionHash(r)
		}
		for _, r := range x.list("select g.id,g.name,g.status,g.revision,k.status as credential_state,k.nonce from node_gateways g left join credentials k on k.id=g.credential_id") {
			x.include("GATEWAY", r)
		}
		for _, r := range x.list("select node_id,gateway_id,revision from node_gateway_devices") {
			direct[field(r, "node_id")] = true
			x.fingerprints["gateway/"+field(r, "node_id")] = selectionHash(r)
		}
	}
	for _, r := range x.list(`select node_id,endpoint_id,capability_id,capability_version,purpose,revision from node_channel_routes`) {
		if x.has("CONNECTION", field(r, "endpoint_id")) {
			direct[field(r, "node_id")] = true
			x.fingerprints[encode([]any{"route", r["node_id"], r["capability_id"], r["purpose"]})] = selectionHash(r)
		}
	}
	for _, r := range x.list(`select b.node_id,b.capability_id,b.capability_version,b.enabled,b.revision,c.direction,c.builtin,c.state,c.revision as definition_revision
 from node_bindings b join node_capabilities c on c.id=b.capability_id and c.version=b.capability_version order by b.node_id,b.capability_id`) {
		n := field(r, "node_id")
		if r["builtin"] == int64(0) && ((r["direction"] == "REPORT" && x.affects("telemetry")) || (r["direction"] == "ACTION" && x.affects("actions"))) {
			direct[n] = true
		}
		if direct[n] || x.affects("nodes") {
			x.fingerprints[encode([]any{"binding", n, r["capability_id"]})] = selectionHash(r)
		}
	}
	for _, r := range x.list("select id,name,revision,state as status,type_id,type_version,server_id from nodes where state<>'REMOVED'") {
		if direct[field(r, "id")] || x.affects("nodes") || r["server_id"] != nil && x.affects("servers") {
			x.include("NODE", r)
		}
	}
	for _, r := range x.list("select g.id,g.name,g.revision,g.member_revision,m.node_id from server_groups g left join node_group_members m on g.id=m.group_id order by g.id,m.node_id") {
		if x.affects("nodes") || x.has("NODE", field(r, "node_id")) {
			x.include("GROUP", r)
		}
	}
	for _, r := range x.list("select id,name,revision,project_id,service_id from service_monitors") {
		if x.affects("monitor") || x.affects("logs") || x.affects("delivery") && r["service_id"] != nil {
			x.include("MONITOR", r)
		}
	}
	for _, r := range x.list("select id,name,revision,project_id from services where archived_at is null") {
		if x.affects("delivery") {
			x.include("SERVICE", r)
		}
	}
	for _, r := range x.list("select id,project_id,target_kind,target_id,target_version from project_resource_links") {
		if x.references(field(r, "target_kind"), field(r, "target_id")) {
			x.projects[field(r, "project_id")] = true
			x.fingerprints["link/"+field(r, "id")] = selectionHash(r)
		}
	}
	for _, r := range x.list("select id,project_id,target_kind,target_id,purpose,capability_id,capability_version,status,revision,terms_json from project_resource_grants where status='ACTIVE'") {
		module := map[string]string{"CONTROL": "actions", "AUTOMATE": "actions", "READ": "telemetry", "SUBSCRIBE": "events", "LOG": "logs"}[field(r, "purpose")]
		if x.references(field(r, "target_kind"), field(r, "target_id")) || x.affects(module) || x.affects("projects") {
			var scope approvedScope
			if e := json.Unmarshal([]byte(field(r, "terms_json")), &scope); e != nil {
				x.err = e
				return
			}
			r["name"] = scope.Name + " · " + field(r, "purpose")
			x.include("GRANT", r)
		}
	}
	for _, r := range x.list("select project_id from project_scene_sets") {
		project := field(r, "project_id")
		set, e := x.sceneSet(project, "")
		if e != nil {
			x.err = e
			return
		}
		for _, role := range set.Roles {
			matched := x.affects("projects") || x.affects("flows")
			for _, inst := range set.Instances {
				b := inst.Bindings[role.ID]
				if x.has("NODE", b.Node) || x.has("GROUP", b.Group) || b.Server != "" && x.affects("servers") || b.Environment != "" && x.affects("delivery") || slices.ContainsFunc(b.Grants, func(id string) bool { return x.has("GRANT", id) }) {
					matched = true
					x.fingerprints[encode([]string{"binding", project, role.ID, inst.ID})] = selectionHash(inst)
				}
			}
			if matched {
				x.roles[[2]string{project, role.ID}] = true
				x.include("ROLE", object{"id": role.ID, "name": role.Name, "project_id": project, "revision": set.Revision})
			}
		}
	}
}
func (x *impactIndex) references(kind, id string) bool {
	return x.affects(modules.Owner("resource", kind)) || x.has(kind, id) || kind == "NODE_GROUP" && x.has("GROUP", id)
}
