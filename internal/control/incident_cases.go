package control

import (
	"fmt"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/url"
	"slices"
	"strings"
)

func (q *request) incidentFrom() string {
	return ` from service_monitor_events e join service_log_sources l on l.id=e.location_id join ` + q.monitorView() + ` m on m.id=l.monitor_id join servers h on h.id=l.server_id `
}

const visibleIncident = "e.kind<>'HOST_RECOVERED'"

type incidentEpisode struct {
	event     object
	anchor    string
	recovered any
}

func (q *request) episode(id string) (*incidentEpisode, error) {
	rows, e := q.rows("select e.id,e.kind,e.status,e.created_at,e.host_event_id,l.id as location,m.id as monitor,m.project_id"+q.incidentFrom()+"where "+visibleIncident+" and e.id=?", id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "告警不存在或已归档")
	}
	event := rows[0]
	v := &incidentEpisode{event: event, anchor: id}
	if root := field(event, "host_event_id"); root != "" {
		v.anchor = root
		e = q.row("select max(host_recovered_at) from service_monitor_events where host_event_id=? and not exists(select 1 from service_monitor_host_outages where event_id=?)", root, root).Scan(&v.recovered)
		return v, e
	}
	if event["kind"] == "RUNNING" {
		return nil, nil
	}
	if event["status"] == "RUNNING" && event["kind"] != "RECOVERED" {
		v.recovered = event["created_at"]
		return v, nil
	}
	loc, at := event["location"], event["created_at"]
	rows, e = q.rows(`select id,created_at from service_monitor_events where location_id=? and host_event_id is null and status<>'RUNNING' and created_at>coalesce((select max(created_at) from service_monitor_events where location_id=? and created_at<? and (status='RUNNING' or host_event_id is not null)),-1) and created_at<=? order by created_at,id limit 1`, loc, loc, at, at)
	if e != nil {
		return nil, e
	}
	if len(rows) > 0 {
		v.anchor = field(rows[0], "id")
		at = rows[0]["created_at"]
	}
	e = q.row("select min(created_at) from service_monitor_events where location_id=? and created_at>=? and status='RUNNING'", loc, at).Scan(&v.recovered)
	return v, e
}
func (q *request) incidentDetail(v *incidentEpisode) (any, error) {
	if v == nil {
		return nil, nil
	}
	rows, e := q.rows("select c.id,c.owner_id,c.revision,c.reviewed_at,u.username from incident_cases c left join users u on u.id=c.owner_id where c.anchor_id=?", v.anchor)
	if e != nil {
		return nil, e
	}
	row := object{"revision": 0}
	history := []object{}
	if len(rows) > 0 {
		row = rows[0]
		history, e = q.rows("select revision,action,actor,previous_owner,next_owner,note,task_id,at from incident_history where case_id=? order by revision desc", row["id"])
		if e != nil {
			return nil, e
		}
	}
	state := "待认领"
	switch {
	case row["reviewed_at"] != nil:
		state = "已复核"
	case v.recovered != nil:
		state = "已恢复、待复核"
	case row["owner_id"] != nil:
		state = "处理中"
	}
	return object{"revision": row["revision"], "owner": row["username"], "state": state, "recoveredAt": v.recovered, "reviewedAt": row["reviewed_at"], "canManage": q.user.Role == "ADMIN" || q.user.ID == row["owner_id"], "history": history}, nil
}
func (a *API) incidentCases(r chi.Router) {
	a.incidentHistory(r)
	const base = "service-monitor-events/{id}/collaboration"
	a.route(r, "GET", base, 200, signed, func(q *request) (any, error) {
		id, e := resourceParam(q, "id")
		if e != nil {
			return nil, e
		}
		v, e := q.episode(id)
		if e != nil {
			return nil, e
		}
		return q.incidentDetail(v)
	})
	a.route(r, "POST", base, 201, operator, changeIncident)
	a.route(r, "GET", "incident-members", 200, operator, func(q *request) (any, error) {
		return q.rows("select id,username from users where status='ACTIVE' and role in('ADMIN','OPERATOR') order by username")
	})
	a.route(r, "GET", "tasks/{id}/incidents", 200, signed, func(q *request) (any, error) {
		id, e := resourceParam(q, "id")
		if e != nil {
			return nil, e
		}
		return q.rows(`select distinct e.id,m.id as "monitorId",l.id as "locationId"`+q.incidentFrom()+"join incident_cases c on c.anchor_id=e.id join incident_history ih on ih.case_id=c.id where "+visibleIncident+" and ih.task_id=?", id)
	})
}
func changeIncident(q *request) (any, error) {
	id, e := resourceParam(q, "id")
	if e != nil {
		return nil, e
	}
	o, e := q.body("action", "revision", "owner", "note", "taskId")
	if e != nil {
		return nil, e
	}
	action := field(o, "action")
	if !slices.Contains([]string{"CLAIM", "TRANSFER", "NOTE", "REVIEW"}, action) || !inRange(o["revision"], 0, 2147483646, true) || !stringField(o, "note", 0, 500, true) {
		return nil, reject(400, "告警操作参数无效")
	}
	for _, k := range []string{"owner", "taskId"} {
		if o[k] != nil {
			s := field(o, k)
			if _, e := uuid.Parse(s); e != nil || len(s) != 36 {
				return nil, reject(400, "资源标识无效")
			}
		}
	}
	if q.api.Database.Dialect == "sqlite" {
		if _, e = q.exec("update service_monitor_events set message=message where id=?", id); e != nil {
			return nil, e
		}
	}
	v, e := q.episode(id)
	if e != nil {
		return nil, e
	}
	if v == nil {
		return nil, reject(400, "该事件无需认领")
	}
	if _, e = q.exec("insert into incident_cases(id,anchor_id,revision,latest_note) values(?,?,0,'') on conflict(anchor_id) do nothing", uuid.NewString(), v.anchor); e != nil {
		return nil, e
	}
	suffix := ""
	if q.api.Database.Dialect == "postgres" {
		suffix = " for update of c"
	}
	rows, e := q.rows("select c.*,u.username from incident_cases c left join users u on u.id=c.owner_id where anchor_id=?"+suffix, v.anchor)
	if e != nil {
		return nil, e
	}
	c := rows[0]
	revision := int64(o["revision"].(float64))
	if c["revision"] != revision || c["reviewed_at"] != nil {
		return nil, reject(409, "记录已更新，请刷新")
	}
	owner, name := c["owner_id"], c["username"]
	note := strings.TrimSpace(field(o, "note"))
	var reviewed any
	if action == "CLAIM" {
		if owner != nil {
			return nil, reject(409, "告警已被认领")
		}
		owner, name = q.user.ID, q.user.Username
	} else {
		if q.user.Role != "ADMIN" && owner != q.user.ID {
			return nil, reject(403, "仅负责人或管理员可修改")
		}
		switch action {
		case "TRANSFER":
			if note == "" || o["owner"] == nil || o["owner"] == owner {
				return nil, reject(400, "请选择新的负责人并填写交接说明")
			}
			members, e := q.rows("select id,username from users where id=? and status='ACTIVE' and role in('ADMIN','OPERATOR')", o["owner"])
			if e != nil {
				return nil, e
			}
			if len(members) == 0 {
				return nil, reject(400, "接手人不可用")
			}
			owner, name = members[0]["id"], members[0]["username"]
		case "REVIEW":
			if v.recovered == nil {
				return nil, reject(409, "监控尚未观测到恢复")
			}
			reviewed = now()
		case "NOTE":
			if note == "" && o["taskId"] == nil {
				return nil, reject(400, "请输入备注或关联任务")
			}
		}
	}
	if o["taskId"] != nil {
		var ok bool
		if q.api.Plan.Has("projects") {
			e = q.row("select exists(select 1 from tasks t left join projects p on p.id=t.project_id where t.id=? and t.deleted_at is null and p.deleted_at is null)", o["taskId"]).Scan(&ok)
		} else {
			e = q.row("select exists(select 1 from tasks where id=? and deleted_at is null and project_id is null)", o["taskId"]).Scan(&ok)
		}
		if e != nil {
			return nil, e
		}
		if !ok {
			return nil, reject(404, "任务不可用")
		}
	}
	revision++
	at := now()
	latest := c["latest_note"]
	if note != "" {
		latest = note
	}
	if _, e = q.exec("update incident_cases set owner_id=?,revision=?,reviewed_at=?,latest_note=?,latest_task=coalesce(?,latest_task) where id=?", owner, revision, reviewed, latest, o["taskId"], c["id"]); e != nil {
		return nil, e
	}
	if _, e = q.exec("insert into incident_history(id,case_id,revision,action,actor,previous_owner,next_owner,note,task_id,at) values(?,?,?,?,?,?,?,?,?,?)", uuid.NewString(), c["id"], revision, action, q.user.Username, c["username"], name, note, o["taskId"], at); e != nil {
		return nil, e
	}
	if action == "TRANSFER" && q.api.Plan.Has("notifications") {
		link := v.event
		if v.anchor != id {
			rows, e := q.rows("select e.id,l.id as location,m.id as monitor,m.project_id"+q.incidentFrom()+"where "+visibleIncident+" and e.id=?", v.anchor)
			if e != nil {
				return nil, e
			}
			if len(rows) > 0 {
				link = rows[0]
			}
		}
		href := "#/service-management/" + url.PathEscape(field(link, "monitor")) + "?locationId=" + url.QueryEscape(field(link, "location")) + "&eventId=" + url.QueryEscape(field(link, "id"))
		if _, e = q.exec("insert into operations_notices(id,user_id,event_key,project_id,title,message,href,level,created_at) values(?,?,?,?,'告警已转交给你',?,?,'WARNING',?)", uuid.NewString(), owner, fmt.Sprintf("%v/%d", c["id"], revision), link["project_id"], q.user.Username+"："+note, href, at); e != nil {
			return nil, e
		}
	}
	return q.incidentDetail(v)
}
