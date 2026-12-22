package control

import (
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
)

func (a *API) grantRoutes(r chi.Router) {
	a.route(r, "POST", grantPath+"/preview", 200, admin, (*request).saveGrant)
	a.route(r, "POST", grantPath, 201, admin, (*request).saveGrant)
	a.route(r, "POST", permitPath+"/revoke", 200, admin, (*request).changeGrant)
	a.route(r, "POST", permitPath+"/approve", 200, operator, (*request).changeGrant)
	a.direct(r, "GET", grantPath, 200, signed, signedSnapshot((*request).listGrants))
	a.direct(r, "GET", permitPath+"/data", 200, signed, signedSnapshot((*request).permitData))
	a.direct(r, "GET", permitPath+"/tasks/{id}", 200, signed, signedSnapshot(permitAction((*request).permitTask)))
	a.direct(r, "GET", grantBase+"/search", 200, signed, signedSnapshot((*request).projectResources))
	a.direct(r, "POST", grantBase+"/resolve", 200, signed, signedSnapshot((*request).projectResources))
	a.route(r, "POST", permitPath+"/actions/preview", 200, operator, permitAction(previewNodeAction))
	a.route(r, "POST", permitPath+"/actions/execute", 201, operator, permitAction(executeNodeAction))
	a.route(r, "POST", permitPath+"/actions/confirmation", 200, operator, permitAction(lookupNodeConfirmation))
	a.route(r, "POST", permitPath+"/actions/retry-preview", 200, operator, permitAction(previewNodeRetry))
}
func (q *request) changeGrant() (any, error) {
	o, e := q.nodeBody("expectedRevision")
	if e != nil {
		return nil, e
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	project, id := chi.URLParam(q.Request, "projectId"), chi.URLParam(q.Request, "grantId")
	gs, e := q.grants(project, id)
	if e != nil {
		return nil, e
	}
	if len(gs) != 1 {
		return nil, grantDenied()
	}
	g := gs[0]
	if e = nodeRevision(o, g.Revision); e != nil {
		return nil, e
	}
	if g.Status == "REVOKED" {
		return nil, reject(409, "授权已撤销")
	}
	status, name := "REVOKED", "project.grant.revoke"
	if strings.HasSuffix(q.URL.Path, "/approve") {
		if q.user.ID != g.Approver || g.Publisher == q.user.ID || g.Subject == q.user.ID || g.Status != "PENDING" {
			return nil, grantDenied()
		}
		status, name = "ACTIVE", "project.grant.approve"
		g.Status = status
		if e = q.liveGrant(g); e != nil {
			return nil, e
		}
	} else if q.user.Role != "ADMIN" {
		return nil, grantDenied()
	}
	if _, e = q.exec("update project_resource_grants set status=?,revision=revision+1,updated_at=? where id=? and revision=?", status, now(), g.ID, g.Revision); e != nil {
		return nil, e
	}
	g.Revision++
	g.Status = status
	return g, q.audit(name, "project-grant", g.ID, g.auditFields())
}
func (q *request) listGrants() (any, error) {
	project := chi.URLParam(q.Request, "projectId")
	if _, _, e := q.grantActor(project, q.user.ID); e != nil {
		return nil, e
	}
	gs, e := q.grants(project, "")
	if e != nil {
		return nil, e
	}
	out := []projectGrant{}
	for _, g := range gs {
		if q.user.Role != "ADMIN" {
			if g.Subject != q.user.ID && g.Approver != q.user.ID || g.Status == "REVOKED" {
				continue
			}
			copy := g
			copy.Status = "ACTIVE"
			if q.liveGrant(copy) != nil {
				continue
			}
		}
		out = append(out, g)
	}
	return out, nil
}

// Project lookup starts from authorized keys. No unfiltered catalog hit,
// unrelated groups, counts, container locations or global deep links escape.
func (q *request) projectResources() (any, error) {
	project := chi.URLParam(q.Request, "projectId")
	if _, _, e := q.grantActor(project, q.user.ID); e != nil {
		return nil, e
	}
	gs, e := q.grants(project, "")
	if e != nil {
		return nil, e
	}
	grants := map[resourceRef][]projectGrant{}
	refs := []resourceRef{}
	for _, g := range gs {
		if g.Subject != q.user.ID || q.liveGrant(g) != nil {
			continue
		}
		key := g.Ref
		key.Version = 0
		if grants[key] == nil {
			refs = append(refs, key)
		}
		grants[key] = append(grants[key], g)
	}
	resolve := q.Method == "POST"
	var requested []resourceRef
	if resolve {
		o, e := q.nodeBody("refs")
		if e != nil {
			return nil, e
		}
		raw := items(o["refs"])
		if len(raw) == 0 || len(raw) > 100 {
			return nil, reject(400, "一次解析 1 至 100 个资源引用")
		}
		for _, v := range raw {
			r, e := parseResourceRef(v)
			if e != nil || r.Kind != field(obj(v), "kind") {
				return nil, reject(400, "请使用规范资源引用")
			}
			requested = append(requested, r)
		}
	} else {
		if !validText(strings.TrimSpace(q.URL.Query().Get("q")), 1, 160) {
			return nil, reject(400, "请提供检索关键词")
		}
	}
	resources := map[resourceRef]resourceItem{}
	for part := range slices.Chunk(refs, 100) {
		current, e := q.resolveAuthorizedRefs(part)
		if e != nil {
			return nil, e
		}
		for _, item := range current {
			item.Related = nil
			item.Href = ""
			allowed := []object{}
			for _, c := range item.Capabilities {
				visible, can := false, false
				for _, g := range grants[item.Ref] {
					if g.Capability.ID == c["key"] && g.Capability.Version == c["version"] {
						visible = true
						can = can || g.Purpose == "CONTROL" && c["ready"] == true && q.api.Plan.Has("actions")
					}
				}
				if visible {
					c["canControl"] = can
					allowed = append(allowed, c)
				}
			}
			item.Capabilities = allowed
			if item.Status == "AVAILABLE" {
				resources[item.Ref] = item
			}
		}
	}
	if resolve {
		out := make([]resourceItem, 0, len(requested))
		for _, r := range requested {
			k := r
			k.Version = 0
			item, ok := resources[k]
			if !ok {
				item = resourceItem{Status: "UNAVAILABLE"}
			}
			item.Ref = r
			if ok && r.Version != 0 && r.Version != item.Revision {
				item.Status = "VERSION_MISMATCH"
				item.Capabilities = nil
			}
			out = append(out, item)
		}
		return object{"items": out}, nil
	}
	hits := []resourceItem{}
	term := strings.ToLower(strings.TrimSpace(q.URL.Query().Get("q")))
	kind := q.URL.Query().Get("kind")
	for _, r := range refs {
		if item, ok := resources[r]; ok && (kind == "" || kind == r.Kind) && strings.Contains(strings.ToLower(item.Name+" "+r.ID), term) {
			hits = append(hits, item)
			if len(hits) > 30 {
				break
			}
		}
	}
	return object{"items": hits[:min(30, len(hits))], "hasMore": len(hits) > 30}, nil
}

func (q *request) permitData() (any, error) {
	g, e := q.grantFor(chi.URLParam(q.Request, "projectId"), chi.URLParam(q.Request, "grantId"), q.user.ID, "READ")
	if e != nil {
		return nil, e
	}
	if len(g.Targets) == 0 {
		return nil, grantDenied()
	}
	c, e := q.nodeCapability(g.Capability.ID, g.Capability.Version)
	if e != nil {
		return nil, e
	}
	var rows []object
	switch {
	case c.Direction == "REPORT" && q.api.Plan.Has("telemetry"):
		rows, e = q.rows(`select l.node_id as "nodeId",l.observed_at as "observedAt",l.received_at as "receivedAt",l.data_json,l.properties_json,b.interval_seconds from node_report_latest l join node_bindings b on l.node_id=b.node_id and l.capability_id=b.capability_id and l.capability_version=b.capability_version where l.capability_id=? and l.capability_version=? and l.node_id in (`+q.listParam()+") order by l.node_id", g.Capability.ID, g.Capability.Version, encode(g.Targets))
	case c.Direction == "ACTION" && q.api.Plan.Has("actions"):
		// Never join on the device alone. The same device can serve two projects.
		rows, e = q.rows(`select x.node_id as "nodeId",x.finished_at as "observedAt",x.status,x.result_json as data_json
 from node_action_targets x join project_grant_usage u on u.task_id=x.task_id
 join project_resource_grants g on g.id=u.grant_id join tasks t on t.id=x.task_id and t.deleted_at is null
 where g.project_id=? and x.capability_id=? and x.capability_version=? and x.node_id in (`+q.listParam()+`)
 and x.result_json is not null and x.finished_at is not null order by x.finished_at desc,x.operation_id limit 100`, g.Project, g.Capability.ID, g.Capability.Version, encode(g.Targets))
	default:
		return nil, grantDenied()
	}
	if e != nil {
		return nil, e
	}
	for _, row := range rows {
		data, e := parseObject(row["data_json"])
		if e != nil {
			return nil, e
		}
		delete(row, "data_json")
		row["data"] = selectFields(data, g.Fields...)
		if c.Direction == "REPORT" {
			meta, err := properties(field(row, "properties_json"), c.Fields, data, "", row["observedAt"].(int64), row["receivedAt"].(int64))
			if err != nil {
				return nil, err
			}
			interval, _ := row["interval_seconds"].(int64)
			delete(row, "properties_json")
			delete(row, "interval_seconds")
			scoped := object{}
			for _, f := range c.Fields {
				if slices.Contains(g.Fields, f.Key) {
					scoped[f.Key] = selectFields(propertyView(meta[f.Key], f, interval, now()), "observedAt", "receivedAt", "freshness", "quality", "intervalSeconds", "historical", "retained")
				}
			}
			row["properties"] = scoped
		}
	}
	return object{"items": rows}, nil
}

func (q *request) permitTask() (any, error) {
	id := chi.URLParam(q.Request, "id")
	if e := q.checkTaskGrant(id); e != nil {
		return nil, e
	}
	rows, e := q.rows("select id,status,created_at as \"createdAt\" from tasks where id=? and deleted_at is null and task_type='NODE_ACTION' and created_by=?", id, q.user.ID)
	if e != nil {
		return nil, e
	}
	if len(rows) != 1 {
		return nil, grantDenied()
	}
	targets, e := q.nodeTaskTargets(id)
	if e != nil {
		return nil, e
	}
	allowed := []object{}
	for _, t := range targets {
		if !slices.Contains(q.grant.Targets, field(t, "nodeId")) {
			return nil, grantDenied()
		}
		allowed = append(allowed, selectFields(t, "nodeId", "nodeName", "operationId", "status", "sentAt", "finishedAt", "receipts", "retryTaskId"))
	}
	rows[0]["nodeTargets"] = allowed
	batches, e := q.nodeBatches(id)
	if e != nil {
		return nil, e
	}
	if len(batches) > 0 {
		rows[0]["nodeBatches"] = batches
	}
	return rows[0], nil
}
