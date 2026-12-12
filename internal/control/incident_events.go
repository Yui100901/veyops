package control

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) incidentHistory(r chi.Router) {
	a.route(r, "GET", "service-monitors/{id}/events", 200, signed, (*request).incidentEventHistory)
	for _, response := range []bool{false, true} {
		path := "service-monitor-events/{id}/context"
		if response {
			path = "service-monitor-responses/{id}/context"
		}
		a.route(r, "GET", path, 200, signed, func(q *request) (any, error) {
			id, e := resourceParam(q, "id")
			if e != nil {
				return nil, e
			}
			fields := `select e.id,m.id as "monitorId",l.id as "locationId"`
			from := incidentEvent
			filter := "e.id=?"
			if response {
				from += " join service_monitor_responses r on r.event_id=e.id "
				filter = "r.id=?"
			} else {
				fields += `,h.id as "serverId",h.name as "serverName",e.message`
			}
			rows, e := q.rows(fields+from+" where "+visibleIncident+" and "+filter, id)
			if e != nil {
				return nil, e
			}
			if len(rows) == 0 {
				if response {
					return nil, nil
				}
				return nil, reject(404, "监控事件不存在或已归档")
			}
			return rows[0], nil
		})
	}
}
func (q *request) incidentEventHistory() (any, error) {
	id, e := resourceParam(q, "id")
	if e != nil {
		return nil, e
	}
	var exists bool
	e = q.row(`select exists(select 1 from service_monitors m left join services s on s.id=m.service_id left join projects p on p.id=m.project_id where m.id=? and s.archived_at is null and p.deleted_at is null union all select 1 from services s join projects p on p.id=s.project_id where s.id=? and s.archived_at is null and p.deleted_at is null)`, id, id).Scan(&exists)
	if e != nil {
		return nil, e
	}
	if !exists {
		return nil, reject(404, "服务监控不存在")
	}
	limit := 20
	params := q.URL.Query()
	if params.Has("limit") {
		v := params.Get("limit")
		n, e := strconv.Atoi(v)
		if e != nil || len(v) > 3 || n < 1 || n > 100 || strings.ContainsAny(v, "+-") {
			return nil, reject(400, "条数应为 1 至 100")
		}
		limit = n
	}
	where := visibleIncident + " and m.id=?"
	args := []any{id}
	for _, filter := range []struct{ param, col string }{{"eventId", "e.id"}, {"locationId", "l.id"}} {
		if params.Has(filter.param) {
			v := params.Get(filter.param)
			if uuid.Validate(v) != nil {
				return nil, reject(400, "事件筛选参数无效")
			}
			where += " and " + filter.col + "=?"
			args = append(args, v)
		}
	}
	if v := params.Get("cursor"); v != "" {
		timePart, after, ok := strings.Cut(v, ".")
		at, e := strconv.ParseInt(timePart, 10, 64)
		if !ok || e != nil || at < 0 || at > (1<<53)-1 || uuid.Validate(after) != nil {
			return nil, reject(400, "事件游标无效")
		}
		where += " and (e.created_at<? or (e.created_at=? and e.id<?))"
		args = append(args, at, at, after)
	}
	rows, e := q.rows(`select m.id as "monitorId",m.name as "monitorName",l.id as "locationId",h.id as "serverId",h.name as "serverName",l.type,m.project_id as "projectId",p.name as "projectName",m.service_id as "serviceId",e.id,e.kind,e.status,e.level,e.message,e.created_at as "createdAt",e.instances_json`+incidentEvent+" where "+where+" order by e.created_at desc,e.id desc limit ?", append(args, limit+1)...)
	if e != nil {
		return nil, e
	}
	var cursor any
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		cursor = fmt.Sprintf("%v.%s", last["createdAt"], field(last, "id"))
	}
	ids := []string{}
	byID := map[string]object{}
	for _, row := range rows {
		var instances []object
		if e = json.Unmarshal([]byte(field(row, "instances_json")), &instances); e != nil {
			return nil, e
		}
		delete(row, "instances_json")
		row["instances"] = instances
		row["responses"] = []object{}
		id := field(row, "id")
		ids = append(ids, id)
		byID[id] = row
	}
	if len(ids) > 0 {
		actions, e := q.rows(`select r.event_id as "eventId",r.plan_id as "planId",p.name as "planName",r.run_id as "runId",f.project_id as "projectId",r.task_id as "taskId" from service_monitor_responses r join operation_plans p on p.id=r.plan_id left join execution_flow_runs f on f.id=r.run_id where r.event_id in(`+q.listParam()+") order by r.created_at,r.id", encode(ids))
		if e != nil {
			return nil, e
		}
		for _, a := range actions {
			row := byID[field(a, "eventId")]
			row["responses"] = append(row["responses"].([]object), a)
		}
	}
	return object{"items": rows, "nextCursor": cursor}, nil
}
