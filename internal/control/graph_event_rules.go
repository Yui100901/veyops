package control

import (
	"encoding/json"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const eventRulesPath = graphPrefix + "/event-triggers"

func (a *API) eventRuleRoutes(r chi.Router) {
	a.direct(r, "GET", eventRulesPath, 200, admin, readSnapshot(admin, (*request).eventRules))
	a.direct(r, "GET", eventRulesPath+"/{trigger}/history", 200, admin, readSnapshot(admin, (*request).eventRuleHistory))
	a.direct(r, "POST", eventRulesPath+"/preflight", 200, admin, readSnapshot(admin, (*request).preflightEventRule))
	a.route(r, "POST", eventRulesPath, 201, admin, (*request).saveEventRule)
	a.route(r, "POST", eventRulesPath+"/{trigger}/pause", 200, admin, (*request).pauseEventRule)
}

func (q *request) eventRules() (any, error) {
	if !q.api.Plan.Has("events") {
		return nil, reject(409, "事件模块未启用")
	}
	project := q.graphProject()
	graph, err := q.graphRow()
	if err != nil {
		return nil, err
	}
	rows, err := q.rows(`select id,user_id,enabled,revision,settings_json,created_at from resource_event_consumers where project_id=? and destination='FLOW' order by created_at desc,id`, project)
	if err != nil {
		return nil, err
	}
	list := []object{}
	for _, r := range rows {
		var b flowEventBinding
		if err = json.Unmarshal([]byte(field(r, "settings_json")), &b); err != nil {
			return nil, err
		}
		list = append(list, object{"id": r["id"], "revision": r["revision"], "enabled": r["enabled"] == int64(1), "updatedAt": r["created_at"], "actorId": r["user_id"], "rule": b.Spec, "count": len(b.Targets), "capability": b.Capability, "valueType": b.ValueType, "propertyRevision": b.PropertyRevision})
	}
	grants, err := q.grants(project, "")
	if err != nil {
		return nil, err
	}
	sources := []object{}
	for _, g := range grants {
		if g.Subject != q.user.ID || g.Purpose != "SUBSCRIBE" || q.liveGrant(g) != nil {
			continue
		}
		values := []object{}
		if q.api.Plan.Has("telemetry") {
			values, err = q.rows(`select id,revision,field_key as field from property_rules where enabled=1 and grant_id=? and grant_revision=? and user_id=? and project_id=? order by updated_at desc`, g.ID, g.Revision, g.Subject, project)
			if err != nil {
				return nil, err
			}
		}
		targets, err := q.rows("select id,name from nodes where id in ("+q.listParam()+") order by name,id", encode(g.Targets))
		if err != nil {
			return nil, err
		}
		sources = append(sources, object{"id": g.ID, "name": g.Name, "capability": g.Capability, "fields": g.Fields, "properties": values, "targets": targets})
	}
	monitors := []object{}
	if q.api.Plan.Has("monitor") {
		monitors, err = q.rows("select m.id,m.name from service_monitors m join services s on s.id=m.service_id where m.project_id=? and s.archived_at is null order by m.name,m.id", project)
		if err != nil {
			return nil, err
		}
	}
	set, err := q.sceneSet(project, "")
	if err != nil {
		return nil, err
	}
	return object{"items": list, "sceneRoles": set.Roles, "grants": sources, "monitors": monitors, "suggestedId": "ev-" + uuid.NewString(), "publishedVersion": graph["publishedVersion"]}, nil
}

func (q *request) eventRuleHistory() (any, error) {
	project := q.graphProject()
	if _, e := q.graphRow(); e != nil {
		return nil, e
	}
	id := chi.URLParam(q.Request, "trigger")
	rows, e := q.rows(`select d.revision,d.status,d.attempts,d.duplicates,d.reason,d.updated_at as "updatedAt",d.result_id as "runId",
 r.status as "runStatus",v.id as "eventId",v.event_type as "eventType",v.origin,v.source_id as "resourceId",v.trace_id as "traceId",v.cause_id as "causeId",v.depth,v.occurred_at as "occurredAt"
 from resource_event_consumers c join resource_event_deliveries d on d.consumer_id=c.id join resource_events v on v.id=d.event_id
 left join execution_flow_runs r on r.id=d.result_id and r.project_id=c.project_id
 where c.project_id=? and c.destination='FLOW' and c.id=? and (v.project_id='' or v.project_id=c.project_id)
 order by d.updated_at desc,v.id limit 100`, project, id)
	return object{"items": rows}, e
}

func (q *request) preflightEventRule() (any, error) { return q.configureEventRule(false) }
func (q *request) saveEventRule() (any, error)      { return q.configureEventRule(true) }

func (q *request) configureEventRule(save bool) (any, error) {
	if save {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
	}
	o, e := q.nodeBody("id", "rule", "expectedRevision", "expectedPlan")
	if e != nil {
		return nil, e
	}
	id, project := field(o, "id"), q.graphProject()
	u, e := uuid.Parse(strings.TrimPrefix(id, "ev-"))
	if e != nil || id != "ev-"+u.String() || u == uuid.Nil {
		return nil, reject(400, "请使用项目生成的事件规则编号")
	}
	var s flowEventSpec
	if e = nodeDecode(o["rule"], &s); e != nil {
		return nil, e
	}
	var old int64
	if v, ok := o["expectedRevision"]; ok && (nodeDecode(v, &old) != nil || old < 0 || old > 1<<31) {
		return nil, reject(400, "修订号无效")
	}
	revision := old + 1
	changed := reject(409, "订阅已变更，请刷新重试")
	prior, e := q.rows("select project_id,destination,revision from resource_event_consumers where id=?", id)
	if e != nil {
		return nil, e
	}
	if len(prior) == 0 && old != 0 || len(prior) > 0 && (prior[0]["project_id"] != project || prior[0]["destination"] != "FLOW" || prior[0]["revision"] != old) {
		return nil, changed
	}
	if old == 0 {
		var n int
		if e = q.row("select count(*) from resource_event_consumers where destination='FLOW' and project_id=?", project).Scan(&n); e != nil {
			return nil, e
		}
		if n >= 256 {
			return nil, reject(409, "本项目的事件规则数量已达到 256 条")
		}
	}
	b, e := q.eventBinding(project, s)
	if e != nil {
		return nil, e
	}
	plan, e := q.previewEventScenes(project, id, revision, &b)
	if e != nil {
		return nil, e
	}
	stamp := selectionHash([]any{project, id, q.user.ID, revision, b})
	if !save {
		return object{"id": id, "revision": revision, "plan": stamp, "targets": b.Targets, "scenes": b.ScenePlans, "capability": b.Capability, "propertyRevision": b.PropertyRevision,
			"valueType": b.ValueType, "version": s.Version, "location": "PLATFORM", "steps": len(plan.selection.Order)}, nil
	}
	if stamp != field(o, "expectedPlan") {
		return nil, reject(409, "订阅来源、执行授权或配置已变化，请重新预览")
	}
	at := now()
	if old == 0 {
		if _, e = q.exec(`insert into resource_event_consumers(id,project_id,user_id,grant_id,grant_revision,topic,type_version,revision,destination,enabled,created_at,settings_json)
   values(?,?,?,?,?,?,?,?,'FLOW',1,?,?)`, id, project, q.user.ID, s.Grant, b.GrantRevision, s.Topic, s.TypeVersion, revision, at, encode(b)); e != nil {
			return nil, e
		}
	} else {
		res, e := q.exec(`update resource_event_consumers set user_id=?,grant_id=?,grant_revision=?,topic=?,type_version=?,revision=?,enabled=1,created_at=?,settings_json=?
   where id=? and project_id=? and revision=? and destination='FLOW'`, q.user.ID, s.Grant, b.GrantRevision, s.Topic, s.TypeVersion, revision, at, encode(b), id, project, old)
		if e != nil {
			return nil, e
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, changed
		}
		if _, e = q.exec("delete from resource_event_targets where consumer_id=?", id); e != nil {
			return nil, e
		}
	}
	for _, target := range b.Targets {
		if _, e = q.exec("insert into resource_event_targets(consumer_id,source_kind,source_id,capability_id,capability_version) values(?,?,?,?,?)", id, b.Kind, target, b.Capability.ID, b.Capability.Version); e != nil {
			return nil, e
		}
	}
	return object{"id": id, "revision": revision, "enabled": true}, q.audit("FLOW_EVENT_SAVE", "FLOW_EVENT", id, object{"projectId": project, "flowId": s.Entry, "version": s.Version, "grantId": s.Grant, "revision": revision, "origin": s.Origin, "eventType": s.Topic})
}

func (q *request) pauseEventRule() (any, error) {
	o, e := q.nodeBody("expectedRevision")
	if e != nil {
		return nil, e
	}
	id, project := chi.URLParam(q.Request, "trigger"), q.graphProject()
	old := nodeInt(o["expectedRevision"])
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	result, e := q.exec(`update resource_event_consumers set enabled=0,revision=revision+1,created_at=? where project_id=? and id=? and destination='FLOW' and revision=? and enabled=1`, now(), project, id, old)
	if e != nil {
		return nil, e
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return nil, reject(409, "订阅已变更或已停用")
	}
	return object{"id": id, "enabled": false, "revision": old + 1}, q.audit("FLOW_EVENT_PAUSE", "FLOW_EVENT", id, object{"projectId": project, "revision": old + 1})
}
