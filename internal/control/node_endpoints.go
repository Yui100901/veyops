package control

import (
	"encoding/json"
	"slices"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/go-chi/chi/v5"
)

// A connector declares exactly the purposes it implements. Registration is
// process-local. Endpoint records cannot install arbitrary adapters or code.
type nodeProtocol = device.Adapter

func registeredProtocols() device.Registry {
	r := device.Registry{}
	for name, a := range map[string]device.Adapter{
		"SSH":     {Module: "servers", Purposes: []string{"DISPATCH"}},
		"HTTPS":   {Module: "https", Purposes: []string{"REPORT", "RECEIPT"}},
		"GATEWAY": {Module: "https", Purposes: []string{"DISPATCH"}},
	} {
		if e := r.Register(name, a); e != nil {
			panic(e)
		}
	}
	return r
}

func (a *API) protocol(name string) (nodeProtocol, bool) {
	p, ok := a.protocols[name]
	return p, ok && a.Plan.Has(p.Module)
}

type routeSpec struct {
	Purpose  string            `json:"purpose"`
	Endpoint string            `json:"endpointId"`
	External string            `json:"externalId"`
	Fields   map[string]string `json:"fields,omitempty"`
}
type channelRoute struct {
	routeSpec
	Version           int    `json:"version"`
	Protocol          string `json:"protocol"`
	Revision          int64  `json:"revision"`
	EndpointRevision  int64  `json:"endpointRevision"`
	Enabled           bool   `json:"enabled"`
	credential, nonce string
}
type channelSet map[string]map[string][]channelRoute

func (q *request) channelRoutes(ids []string) (channelSet, error) {
	result := channelSet{}
	if len(ids) == 0 {
		return result, nil
	}
	rows, err := q.rows(`select r.node_id,r.capability_id,r.capability_version,r.purpose,r.endpoint_id,r.external_id,r.fields_json,r.revision,
 e.protocol,e.config_json,e.revision as endpoint_revision,e.credential_id,k.nonce,
 case when e.status='ACTIVE' and (e.credential_id is null or k.status='ACTIVE' and k.nonce<>'') then 1 else 0 end as enabled
 from node_channel_routes r join node_endpoints e on e.id=r.endpoint_id left join credentials k on k.id=e.credential_id
 where r.node_id in (`+q.listParam()+") order by r.node_id,r.capability_id,r.purpose", encode(ids))
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		id, cap := field(v, "node_id"), field(v, "capability_id")
		if result[id] == nil {
			result[id] = map[string][]channelRoute{}
		}
		route := channelRoute{routeSpec: routeSpec{Purpose: field(v, "purpose"), Endpoint: field(v, "endpoint_id"), External: field(v, "external_id")},
			Version: int(v["capability_version"].(int64)), Protocol: field(v, "protocol"), Revision: v["revision"].(int64), EndpointRevision: v["endpoint_revision"].(int64), Enabled: v["enabled"] == int64(1), credential: field(v, "credential_id"), nonce: field(v, "nonce")}
		if route.Protocol == "WSS" {
			cfg := socketPolicy(field(v, "config_json"))
			route.Enabled = route.Enabled && cfg.External == route.External && slices.Contains(cfg.Purposes, route.Purpose)
		}
		if err = json.Unmarshal([]byte(field(v, "fields_json")), &route.Fields); err != nil {
			return nil, err
		}
		result[id][cap] = append(result[id][cap], route)
	}
	return result, nil
}

func routePurposes(c nodeCapability) []string {
	if c.Direction == "REPORT" {
		return []string{"REPORT"}
	}
	if c.Builtin {
		return []string{"DISPATCH"}
	}
	return []string{"DISPATCH", "RECEIPT"}
}

// Mappings are total, one-to-one renames. No transforms, expressions or
// ambiguous collisions with implicitly unchanged keys are accepted.
func (s routeSpec) fieldMap(c nodeCapability) (map[string]string, error) {
	fields := c.Fields
	if s.Purpose == "RECEIPT" {
		fields = c.Result
	}
	mapped := map[string]string{}
	seen := map[string]bool{}
	for _, f := range fields {
		k := f.Key
		if other, ok := s.Fields[k]; ok {
			if !nodeFieldKey.MatchString(other) || !validNodeKey(other) {
				return nil, reject(400, "字段映射只能使用标识符")
			}
			k = other
		}
		if seen[k] {
			return nil, reject(400, "映射后的字段不能重名")
		}
		seen[k] = true
		mapped[f.Key] = k
	}
	for k := range s.Fields {
		if mapped[k] == "" {
			return nil, reject(400, "字段未在此能力版本和用途中声明")
		}
	}
	return mapped, nil
}

func (q *request) validRoutes(id string, b nodeBinding) bool {
	purposes := routePurposes(b.nodeCapability)
	if len(b.routes) != len(purposes) || b.Builtin {
		return false
	}
	for i, r := range b.routes {
		p, ok := q.api.protocol(r.Protocol)
		if !ok || !r.Enabled || r.Purpose != purposes[i] || r.Version != b.Version || !slices.Contains(p.Purposes, r.Purpose) {
			return false
		}
		if _, e := r.fieldMap(b.nodeCapability); e != nil {
			return false
		}
		if p.Available != nil && !p.Available(id, r.Endpoint, r.External) {
			return false
		}
	}
	return true
}

func (a *API) nodeRouteHandlers(r chi.Router) {
	a.direct(r, "GET", "nodes/{id}/routes", 200, admin, readSnapshot(admin, (*request).getChannels))
	a.route(r, "POST", "nodes/{id}/routes/preview", 200, admin, (*request).configureChannels)
	a.route(r, "PUT", "nodes/{id}/routes", 200, admin, (*request).configureChannels)
}

func (q *request) getChannels() (any, error) {
	id := chi.URLParam(q.Request, "id")
	nodes, e := q.rows("select id,revision from nodes where state<>'REMOVED' and id=?", id)
	if e != nil {
		return nil, e
	}
	if len(nodes) == 0 {
		return nil, reject(404, "节点不存在")
	}
	bindings, e := q.effectiveNodeBindings([]string{id})
	if e != nil {
		return nil, e
	}
	registered, e := q.rows(`select e.id,e.name,e.protocol,e.revision,e.config_json from node_endpoints e left join credentials k on k.id=e.credential_id
 where e.status='ACTIVE' and (e.credential_id is null or k.status='ACTIVE' and k.nonce<>'') order by e.name,e.id`)
	if e != nil {
		return nil, e
	}
	endpoints := []object{}
	for _, row := range registered {
		if p, ok := q.api.protocol(field(row, "protocol")); ok {
			row["purposes"] = p.Purposes
			if row["protocol"] == "WSS" {
				cfg := socketPolicy(field(row, "config_json"))
				row["purposes"] = cfg.Purposes
				row["externalId"] = cfg.External
			}
			delete(row, "config_json")
			endpoints = append(endpoints, row)
		}
	}
	// Dynamic projections keep pre-upgrade and newly created legacy bindings
	// in sync with rotation, disable, group changes and host key updates.
	gateways, e := q.rows("select d.gateway_id,d.external_id,d.revision,g.revision as endpoint_revision from node_gateway_devices d join node_gateways g on g.id=d.gateway_id where d.node_id=?", id)
	if e != nil {
		return nil, e
	}
	identities, e := q.rows("select capability_id,revision from node_identities where node_id=?", id)
	if e != nil {
		return nil, e
	}
	revisions := map[string]int64{}
	for _, v := range identities {
		revisions[field(v, "capability_id")] = v["revision"].(int64)
	}
	items := []object{}
	for _, b := range bindings[id] {
		routes := b.routes
		legacy := len(routes) == 0
		if legacy {
			for _, purpose := range routePurposes(b.nodeCapability) {
				r := channelRoute{routeSpec: routeSpec{Purpose: purpose, External: id, Fields: map[string]string{}}, Version: b.Version, Protocol: b.Protocol, Enabled: b.Ready, Revision: b.BindingRevision}
				switch {
				case b.Builtin:
					r.Endpoint = id
					r.EndpointRevision = nodes[0]["revision"].(int64)
				case purpose == "REPORT" || purpose == "RECEIPT":
					r.Endpoint = "https:direct"
					r.Protocol = "HTTPS"
					r.EndpointRevision = revisions[b.ID]
				case len(gateways) > 0:
					g := gateways[0]
					r.Endpoint = field(g, "gateway_id")
					r.External = field(g, "external_id")
					r.Revision = g["revision"].(int64)
					r.EndpointRevision = g["endpoint_revision"].(int64)
				}
				routes = append(routes, r)
			}
		}
		items = append(items, object{"id": b.ID, "version": b.Version, "legacy": legacy, "routes": routes, "ready": b.Ready, "reason": b.Reason})
	}
	return object{"revision": nodes[0]["revision"], "endpoints": endpoints, "items": items}, nil
}
