package control

import (
	"encoding/json"
	"strconv"
	"strings"
)

func (q *request) dashboard() (any, error) {
	counters, err := q.rows(`select count(*) as total,count(*) filter(where status='ONLINE') as online,count(*) filter(where status='OFFLINE') as offline,
		count(*) filter(where status='UNKNOWN') as unknown from servers where is_active=1`)
	if err != nil {
		return nil, err
	}
	out := object{"servers": counters[0]}
	var projects, tasks, active int64
	if q.api.Plan.Has("projects") {
		if err = q.row("select count(*) from projects where deleted_at is null and id<>?", systemProject).Scan(&projects); err != nil {
			return nil, err
		}
	}
	if err = q.row(`select count(*),count(*) filter(where status in ('PENDING','RUNNING','CANCEL_REQUESTED')) from tasks where deleted_at is null`).Scan(&tasks, &active); err != nil {
		return nil, err
	}
	out["projects"], out["totalTasks"], out["activeTasks"] = projects, tasks, active
	if q.api.Plan.Has("delivery") {
		if err = q.deliveryDashboard(out); err != nil {
			return nil, err
		}
	} else {
		out["services"] = object{"total": 0, "abnormal": 0, "running": 0}
		out["recentDeployments"] = []object{}
	}
	out["recentTasks"], err = q.recentTasks(6, false)
	if err != nil {
		return nil, err
	}
	out["recentFailedTasks"], err = q.recentTasks(6, true)
	return out, err
}

func (q *request) deliveryDashboard(out object) error {
	services, err := q.rows(`with live as(select id from projects where deleted_at is null and id<>?),ranked as(
		select d.service_id,d.status,d.health_status,row_number() over(partition by r.project_id,d.service_id,d.environment_id,d.server_id,d.release_scope_key
		order by coalesce(d.started_at,r.created_at) desc,r.created_at desc,d.id desc) as seq
		from deployment_records d join pipeline_runs r on r.id=d.pipeline_run_id join live l on l.id=r.project_id
		join environments env on env.id=d.environment_id join servers h on h.id=d.server_id and h.is_active=1
	),health as(select service_id,count(*) filter(where status in (`+failedTaskStates+`) or health_status in ('FAILED','UNKNOWN')) as abnormal,
		count(*) filter(where status='SUCCESS' and health_status='HEALTHY') as healthy from ranked where seq=1 group by service_id)
		select count(*) as total,count(*) filter(where h.abnormal>0) as abnormal,count(*) filter(where h.abnormal=0 and h.healthy>0) as running
		from services s join live p on p.id=s.project_id left join health h on h.service_id=s.id`, systemProject)
	if err != nil {
		return err
	}
	out["services"] = services[0]
	out["recentDeployments"], err = q.rows(`select d.id,r.task_id as "taskId",r.project_id as "projectId",d.service_id as "serviceId",d.environment_id as "environmentId",
		d.server_id as "serverId",d.status,d.health_status as "healthStatus",d.release_version as "releaseVersion",d.started_at as "startedAt",
		d.finished_at as "finishedAt",p.name as "projectName",s.name as "serviceName",e.name as "environmentName",r.created_at as "createdAt",
		coalesce(h.name,t.server_name_snapshot) as "serverName" from deployment_records d join pipeline_runs r on r.id=d.pipeline_run_id
		join projects p on p.id=r.project_id join services s on s.id=d.service_id join environments e on e.id=d.environment_id
		join task_targets t on t.id=d.task_target_id left join servers h on h.id=d.server_id where p.deleted_at is null and p.id<>?
		order by coalesce(d.started_at,r.created_at) desc,r.created_at desc,d.id desc limit 6`, systemProject)
	return err
}

const monitorLocationFields = `m.id as "monitorId",m.name as "monitorName",l.id as "locationId",h.id as "serverId",h.name as "serverName",
	l.type,m.project_id as "projectId",m.project_label as "projectName",m.service_id as "serviceId"`

func (q *request) monitorActivity() (any, error) {
	limit := 20
	if raw, ok := q.URL.Query()["limit"]; ok {
		if len(raw) != 1 || len(raw[0]) > 3 || strings.ContainsAny(raw[0], "+-") {
			return nil, reject(400, "条数应为 1 至 100")
		}
		v, e := strconv.Atoi(raw[0])
		if e != nil || v < 1 || v > 100 {
			return nil, reject(400, "条数应为 1 至 100")
		}
		limit = v
	}
	events, err := q.rows("select "+monitorLocationFields+`,e.id,e.kind,e.status,e.level,e.message,e.created_at as "createdAt",e.instances_json`+q.incidentFrom()+" where "+visibleIncident+" order by e.created_at desc,e.id desc limit ?", limit)
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		var instances []object
		if err = json.Unmarshal([]byte(field(e, "instances_json")), &instances); err != nil {
			return nil, err
		}
		delete(e, "instances_json")
		e["instances"] = instances
	}
	from := ` from service_log_sources l join ` + q.monitorView() + ` m on m.id=l.monitor_id join servers h on h.id=l.server_id
		left join service_monitor_observations o on o.location_id=l.id
		where l.monitor_enabled=1 and l.removed_at is null and h.is_active=1`
	issues, err := q.rows("select " + monitorLocationFields + `,o.status,o.message,o.checked_at as "checkedAt",(select e.id from service_monitor_events e
		where e.location_id=l.id and e.status=o.status order by e.created_at desc,e.id desc limit 1) as "latestEventId"` + from + " and o.status not in ('RUNNING','PENDING') order by o.checked_at desc,l.id limit 8")
	if err != nil {
		return nil, err
	}
	var total, active int64
	if err = q.row("select count(*) filter(where o.status not in ('RUNNING','PENDING')),count(*)"+from).Scan(&total, &active); err != nil {
		return nil, err
	}
	return object{"items": events, "issues": issues, "issueCount": total, "monitoredLocations": active}, nil
}
