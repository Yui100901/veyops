package control

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const eventGrant = permitPath + "/events"
const eventSubs = permitPath + "/event-subscriptions"

func (a *API) resourceEventRoutes(r chi.Router) {
	a.route(r, "POST", "nodes/{id}/events", 200, public, func(q *request) (any, error) {
		return q.jobTransaction(func() (any, error) {
			m, o, e := q.directObservation(chi.URLParam(q.Request, "id"), "EVENT", "eventType", "typeVersion", "level", "data")
			if e != nil {
				return nil, e
			}
			return q.deviceEvent(m, o, strings.TrimPrefix(q.Header.Get("Authorization"), "Bearer "))
		})
	})
	for _, base := range []string{"nodes/{id}/events", "projects/{projectId}/events", "service-monitors/{monitorId}/timeline", eventGrant} {
		a.direct(r, "GET", base, 200, signed, signedSnapshot((*request).eventTimeline))
		a.direct(r, "GET", base+"/{eventId}", 200, signed, signedSnapshot((*request).eventTimeline))
	}
	a.route(r, "POST", eventSubs, 201, signed, (*request).eventSubscription)
	a.route(r, "DELETE", eventSubs+"/{consumer}", 200, signed, (*request).eventSubscription)
	a.direct(r, "GET", eventSubs, 200, signed, signedSnapshot((*request).eventSubscription))
	a.direct(r, "GET", eventSubs+"/{consumer}/deliveries", 200, signed, signedSnapshot((*request).eventTimeline))
}

func (q *request) eventTimeline() (any, error) {
	param := func(s string) string { return chi.URLParam(q.Request, s) }
	id, project, grant, monitor, one, consumer := param("id"), param("projectId"), param("grantId"), param("monitorId"), param("eventId"), param("consumer")
	p := q.URL.Query()
	limit, e := nodePageNumber(p.Get("limit"), 50, 200)
	if e != nil {
		return nil, e
	}
	var g *projectGrant
	var args []any
	selectCols, where := "v.*", ""
	join := ""
	switch {
	case grant != "":
		purpose := "READ"
		if consumer != "" {
			purpose = "SUBSCRIBE"
		}
		g, e = q.grantFor(project, grant, q.user.ID, purpose)
		if e != nil || len(g.Targets) == 0 {
			return nil, grantDenied()
		}
		where = "v.source_kind='NODE' and v.source_id in (" + q.listParam() + ") and v.capability_id=? and v.capability_version=? and (v.project_id='' or v.project_id=?)"
		args = []any{encode(g.Targets), g.Capability.ID, g.Capability.Version, project}
		if consumer != "" {
			join = " join resource_event_deliveries d on d.event_id=v.id join resource_event_consumers c on c.id=d.consumer_id"
			selectCols += ",d.status,d.reason,d.attempts,d.updated_at,d.result_id"
			where += " and c.id=? and c.user_id=? and c.grant_id=? and c.grant_revision=? and c.project_id=? and c.destination in ('INBOX','NOTICE')"
			args = append(args, consumer, q.user.ID, g.ID, g.Revision, g.Project)
		}
	case q.user.Restricted:
		return nil, grantDenied()
	case id != "":
		where = "v.source_kind='NODE' and v.source_id=?"
		args = []any{id}
	case monitor != "":
		if ok, err := q.monitorExists(monitor); err != nil {
			return nil, err
		} else if !ok {
			return nil, reject(404, "监控资源不存在或已归档")
		}
		where = "v.source_kind='MONITOR' and v.source_id=?"
		args = []any{monitor}
	case project != "":
		where = "v.project_id=? and exists(select 1 from projects p where p.id=v.project_id and p.deleted_at is null)"
		args = []any{project}
	default:
		return nil, grantDenied()
	}
	if one != "" {
		where += " and v.id=?"
		args = append(args, one)
	}
	if topic := p.Get("eventType"); topic != "" {
		if !eventName.MatchString(topic) {
			return nil, reject(400, "请检查事件类型")
		}
		where += " and v.event_type=?"
		args = append(args, topic)
	}
	if level := p.Get("level"); level != "" {
		if !eventLevel(level) {
			return nil, reject(400, "请检查事件等级")
		}
		where += " and v.level=?"
		args = append(args, level)
	}
	if source := p.Get("sourceId"); source != "" {
		where += " and v.source_id=?"
		args = append(args, source)
	}
	if cap := p.Get("capability"); cap != "" {
		where += " and v.capability_id=?"
		args = append(args, cap)
	}
	if live := p.Get("live"); live != "" {
		if live != "true" && live != "false" {
			return nil, reject(400, "请检查事件时效筛选")
		}
		where += " and v.live=?"
		args = append(args, nodeBit(live == "true"))
	}
	for _, f := range [][2]string{{"from", "occurred_at>="}, {"to", "occurred_at<="}, {"typeVersion", "type_version="}, {"version", "capability_version="}} {
		if raw := p.Get(f[0]); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n < 0 || n > 1<<53-1 {
				return nil, reject(400, "请检查事件版本或时间范围")
			}
			where += " and v." + f[1] + "?"
			args = append(args, n)
		}
	}
	filter := tokenHash(encode([]any{where, args, q.user.ID}))
	if raw := p.Get("cursor"); raw != "" {
		var c reportCursor
		b, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || len(b) > 512 || json.Unmarshal(b, &c) != nil || c.Scope != filter || c.Observed < 1 || !nodeMessageID.MatchString(c.Message) {
			return nil, reject(400, "事件游标失效，请重新查询")
		}
		where += " and (v.received_at<? or (v.received_at=? and v.id<?))"
		args = append(args, c.Observed, c.Observed, c.Message)
	}
	rows, e := q.rows("select "+selectCols+" from resource_events v"+join+" where "+where+" order by v.received_at desc,v.id desc limit ?", append(args, limit+1)...)
	if e != nil {
		return nil, e
	}
	out := object{"retentionDays": 30}
	events := []any{}
	for i, r := range rows {
		if i == limit {
			prev := rows[i-1]
			out["nextCursor"] = base64.RawURLEncoding.EncodeToString([]byte(encode(reportCursor{filter, prev["received_at"].(int64), field(prev, "id")})))
			break
		}
		v, err := eventFromRow(r)
		if err != nil {
			return nil, err
		}
		if g != nil {
			v.Data = selectFields(v.Data, g.Fields...)
			v.Evidence = selectFields(v.Evidence, "protocol", "historical", "retained")
			v.Cause = ""
		}
		if one != "" {
			return v, nil
		}
		if consumer == "" {
			events = append(events, v)
		} else {
			delivery := object{"id": v.ID, "status": r["status"], "reason": r["reason"], "attempts": r["attempts"], "updatedAt": r["updated_at"]}
			if r["status"] == "DELIVERED" {
				delivery["event"] = v
			}
			events = append(events, delivery)
		}
	}
	if one != "" {
		return nil, reject(404, "未找到此范围内的事件")
	}
	out["items"] = events
	if id != "" {
		out["presence"], e = q.rows(`select capability_id as id,capability_version as version,state,protocol,last_live as "lastLive",changed_at as "changedAt" from node_presence where node_id=? order by capability_id,capability_version`, id)
	}
	return out, e
}

func (q *request) eventSubscription() (any, error) {
	if q.Method != "GET" {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
	}
	project, grant := chi.URLParam(q.Request, "projectId"), chi.URLParam(q.Request, "grantId")
	g, e := q.grantFor(project, grant, q.user.ID, "SUBSCRIBE")
	if e != nil || len(g.Targets) == 0 {
		return nil, grantDenied()
	}
	switch q.Method {
	case "GET":
		rows, err := q.rows(`select id,topic as "eventType",type_version as "typeVersion",revision,enabled,destination,created_at as "createdAt"
   from resource_event_consumers where user_id=? and grant_id=? and project_id=? and grant_revision=? and destination in ('INBOX','NOTICE') order by created_at desc,id`, q.user.ID, g.ID, g.Project, g.Revision)
		return object{"items": rows}, err
	case "DELETE":
		id := chi.URLParam(q.Request, "consumer")
		result, err := q.exec(`update resource_event_consumers set enabled=0 where id=? and user_id=? and grant_id=? and grant_revision=? and project_id=? and destination in ('INBOX','NOTICE')`, id, q.user.ID, g.ID, g.Revision, g.Project)
		if err != nil {
			return nil, err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return nil, grantDenied()
		}
		return object{"id": id, "enabled": false}, q.audit("EVENT_UNSUBSCRIBE", "EVENT_SUBSCRIPTION", id, object{"grantId": grant})
	}
	o, err := q.nodeBody("eventType", "typeVersion", "destination")
	if err != nil {
		return nil, err
	}
	topic, version, to := field(o, "eventType"), nodeInt(o["typeVersion"]), field(o, "destination")
	if !eventName.MatchString(topic) || version < 1 || version > 1000000 || !slices.Contains([]string{"INBOX", "NOTICE"}, to) {
		return nil, reject(400, "请输入事件类型、版本和订阅方式")
	}
	if to == "NOTICE" && (!q.api.Plan.Has("notifications") || q.user.Restricted) {
		return nil, grantDenied()
	}
	var n int
	if err = q.row("select count(*) from resource_event_consumers where user_id=? and grant_id=? and enabled=1", q.user.ID, g.ID).Scan(&n); err != nil {
		return nil, err
	}
	if n >= 32 {
		return nil, reject(409, "每个授权最多 32 个订阅")
	}
	if err = q.row("select count(*) from resource_event_consumers where user_id=? and grant_id=? and enabled=1 and topic=? and type_version=? and destination=?", q.user.ID, g.ID, topic, version, to).Scan(&n); err != nil {
		return nil, err
	}
	if n != 0 {
		return nil, reject(409, "订阅已存在")
	}
	id := uuid.NewString()
	if _, err = q.exec(`insert into resource_event_consumers(id,project_id,user_id,grant_id,grant_revision,topic,type_version,revision,destination,enabled,created_at) values(?,?,?,?,?,?,?,1,?,1,?)`, id, g.Project, g.Subject, g.ID, g.Revision, topic, version, to, now()); err != nil {
		return nil, err
	}
	for _, target := range g.Targets {
		if _, err = q.exec("insert into resource_event_targets(consumer_id,source_kind,source_id,capability_id,capability_version) values(?,'NODE',?,?,?)", id, target, g.Capability.ID, g.Capability.Version); err != nil {
			return nil, err
		}
	}
	return object{"id": id, "revision": 1}, q.audit("EVENT_SUBSCRIBE", "EVENT_SUBSCRIPTION", id, object{"grantId": grant, "eventType": topic, "destination": to})
}
