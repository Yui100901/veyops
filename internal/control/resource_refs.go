package control

import (
	"net/url"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/modules"
	"github.com/go-chi/chi/v5"
)

// A reference is never a bearer capability. Only the provider may resolve its
// IDs, including aliases. Titles, host names and device numbers are not keys.
type resourceRef struct {
	Module  string `json:"module"`
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Version int64  `json:"version,omitempty"`
}

func newResourceRef(kind, id string) resourceRef {
	switch kind {
	case "SERVER":
		kind = "NODE"
	case "SERVER_GROUP":
		kind = "NODE_GROUP"
	}
	return resourceRef{Module: modules.Owner("resource", kind), Kind: kind, ID: id}
}
func parseResourceRef(raw any) (resourceRef, error) {
	o := obj(raw)
	kind, id := field(o, "kind"), field(o, "id")
	ref := newResourceRef(kind, id)
	if !known(o, "module", "kind", "id", "version") || !validText(id, 1, 320) || strings.ContainsAny(id, "\x00\r\n") || ref.Module == "" || field(o, "module") != modules.Owner("resource", kind) || !supportedRef(ref.Kind) {
		return ref, reject(400, "请核对资源模块、类型与稳定 ID")
	}
	if v, ok := o["version"]; ok {
		n, valid := v.(float64)
		if !valid || n < 1 || n > 9007199254740991 || n != float64(int64(n)) {
			return ref, reject(400, "资源版本无效")
		}
		ref.Version = int64(n)
	}
	return ref, nil
}

type refProvider func(*request, resourceEntries, []string) error

var refProviders = map[string]refProvider{
	"MONITOR": (*request).resolveMonitorRefs,
	"NODE":    (*request).resolveNodeRefs, "NODE_GROUP": (*request).resolveGroupRefs,
	"GATEWAY": (*request).resolveGatewayRefs, "CONTAINER": (*request).resolveContainerRefs,
}

func supportedRef(kind string) bool {
	_, delivery := deliveryProviders[kind]
	return delivery || refProviders[kind] != nil
}

type resourceItem struct {
	Ref              resourceRef `json:"ref"`
	Status           string      `json:"status"`
	Name             string      `json:"name,omitempty"`
	Href             string      `json:"href,omitempty"`
	State            string      `json:"state,omitempty"`
	Revision         int64       `json:"revision,omitempty"`
	Capabilities     []object    `json:"capabilities,omitempty"`
	serverCompatible bool
	Related          []resourceRef `json:"related,omitempty"`
}

func (a *API) resourceProviders(r chi.Router) {
	a.direct(r, "POST", "resources/resolve", 200, signed, signedSnapshot((*request).resolveResources))
	a.route(r, "GET", "resources/search", 200, signed, (*request).resourceSearch)
}
func (q *request) resolveResources() (any, error) {
	body, err := q.nodeBody("refs")
	if err != nil {
		return nil, err
	}
	raw := items(body["refs"])
	if len(raw) == 0 || len(raw) > 100 {
		return nil, reject(400, "一次解析 1 至 100 个资源引用")
	}
	refs := make([]resourceRef, len(raw))
	for i, v := range raw {
		refs[i], err = parseResourceRef(v)
		if err != nil {
			return nil, err
		}
	}
	entries, err := q.resolveRefs(refs)
	if err != nil {
		return nil, err
	}
	for i, item := range entries {
		if kind := field(obj(raw[i]), "kind"); kind == "SERVER" || kind == "SERVER_GROUP" {
			if !q.api.Plan.Has("servers") {
				entries[i] = resourceItem{Ref: item.Ref, Status: "MODULE_DISABLED"}
			} else if !item.serverCompatible {
				entries[i] = resourceItem{Ref: item.Ref, Status: "UNAVAILABLE"}
			}
		}
	}
	return object{"items": entries}, nil
}

type resourceEntries map[resourceRef]*resourceItem

func (e resourceEntries) get(kind, id string) *resourceItem { return e[newResourceRef(kind, id)] }
func (r *resourceItem) fill(name, state, href string, revision int64) {
	if r == nil {
		return
	}
	r.Name, r.State, r.Href, r.Revision, r.Status = name, state, href, revision, "AVAILABLE"
	if state == "ARCHIVED" || state == "REMOVED" {
		r.Status = "ARCHIVED"
		r.Href = ""
	}
}
func (r *resourceItem) relate(kind, id string) {
	if r == nil || id == "" || r.Status != "AVAILABLE" {
		return
	}
	other := newResourceRef(kind, id)
	if !slices.Contains(r.Related, other) {
		r.Related = append(r.Related, other)
	}
}
func (q *request) resolveRefs(refs []resourceRef) ([]resourceItem, error) {
	if q.user.Restricted {
		return nil, grantDenied()
	}
	return q.resolveAuthorizedRefs(refs)
}

// Only call after checking the entire input set. Project providers filter
// relationships, capabilities and links again before returning the result.
func (q *request) resolveAuthorizedRefs(refs []resourceRef) ([]resourceItem, error) {
	entries := resourceEntries{}
	byKind := map[string][]string{}
	for _, r := range refs {
		r.Version = 0
		if entries[r] != nil {
			continue
		}
		item := &resourceItem{Ref: r, Status: "UNAVAILABLE"}
		entries[r] = item
		if r.Kind == "GATEWAY" && q.user.Role != "ADMIN" {
			continue
		}
		if !q.api.Plan.Has(r.Module) {
			item.Status = "MODULE_DISABLED"
			continue
		}
		byKind[r.Kind] = append(byKind[r.Kind], r.ID)
	}
	// Bound the number of round trips by provider count, not selection size.
	for kind, ids := range byKind {
		var err error
		if resolve := refProviders[kind]; resolve != nil {
			err = resolve(q, entries, ids)
		} else {
			err = q.resolveDeliveryRefs(entries, kind, ids)
		}
		if err != nil {
			return nil, err
		}
	}
	out := make([]resourceItem, len(refs))
	for i, r := range refs {
		item := *entries.get(r.Kind, r.ID)
		item.Ref = r
		if item.Status == "AVAILABLE" && r.Version != 0 && r.Version != item.Revision {
			item.Status = "VERSION_MISMATCH"
			item.Href = ""
			item.Capabilities = nil
			item.Related = nil
		}
		out[i] = item
	}
	return out, nil
}
func (q *request) resolveNodeRefs(entries resourceEntries, ids []string) error {
	rows, err := q.rows("select id,name,state,revision,type_id from nodes where id in ("+q.listParam()+")", encode(ids))
	if err != nil {
		return err
	}
	bindings, err := q.effectiveNodeBindings(ids)
	if err != nil {
		return err
	}
	hasServers := false
	for _, row := range rows {
		hasServers = hasServers || row["type_id"] == "server"
	}
	var protected map[string]bool
	if hasServers {
		b, e := q.productionBoundaries()
		if e != nil {
			return e
		}
		protected = protectedServerIDs(b)
	}
	for _, row := range rows {
		id := field(row, "id")
		item := entries.get("NODE", id)
		item.serverCompatible = row["type_id"] == "server"
		href := "#/nodes?nodeId=" + url.QueryEscape(id)
		if row["type_id"] == "server" && q.api.Plan.Has("servers") && row["state"] == "ACTIVE" {
			href = "#/servers?serverId=" + url.QueryEscape(id)
		}
		item.fill(field(row, "name"), field(row, "state"), href, row["revision"].(int64))
		if item.Status != "AVAILABLE" {
			continue
		}
		for _, b := range bindings[id] {
			if b.Enabled && b.State == "PUBLISHED" {
				item.Capabilities = append(item.Capabilities, object{"key": b.ID, "version": b.Version, "direction": b.Direction, "ready": b.Ready, "canControl": b.CanControl && !protected[id] && b.Ready})
			}
		}
	}
	if q.api.Plan.Has("https") && q.user.Role == "ADMIN" {
		related, e := q.rows("select node_id,gateway_id from node_gateway_devices where node_id in ("+q.listParam()+") order by node_id", encode(ids))
		if e != nil {
			return e
		}
		for _, v := range related {
			entries.get("NODE", field(v, "node_id")).relate("GATEWAY", field(v, "gateway_id"))
		}
	}
	if q.api.Plan.Has("delivery") {
		if err = q.resourceHostServices(entries, "server_id", ids); err != nil {
			return err
		}
	}
	if hasServers && q.api.Plan.Has("monitor") {
		return q.resourceContainers(entries, "server_id", ids)
	}
	return nil
}
