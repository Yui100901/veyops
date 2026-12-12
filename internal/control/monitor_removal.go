package control

import (
	"database/sql"
	"errors"
	"net/url"
)

func (q *request) removeMonitor() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	var service sql.NullString
	err = q.row(`select m.service_id from service_monitors m left join services s on s.id=m.service_id left join projects p on p.id=m.project_id
		where m.id=? and s.archived_at is null and p.deleted_at is null`, id).Scan(&service)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "监控资源不存在或已归档")
	}
	if err != nil {
		return nil, err
	}
	if service.Valid {
		if _, err = q.exec(`insert into service_runtime_discovery(service_id,server_id,revision,attempts,suppressed)
			select distinct service_id,server_id,1,0,1 from service_log_sources where service_id=?
			on conflict(service_id,server_id) do nothing`, service.String); err != nil {
			return nil, err
		}
		if _, err = q.exec("update service_runtime_discovery set suppressed=1,next_at=null where service_id=?", service.String); err != nil {
			return nil, err
		}
		empty := collection{Mode: "DOCKER", Servers: []string{}, Locations: []location{}}
		if _, err = q.exec("update services set log_settings_json=?,revision=revision+1,updated_at=? where id=?", encode(empty), now(), service.String); err != nil {
			return nil, err
		}
	}
	if err = q.preserveMonitorIncidents(id); err != nil {
		return nil, err
	}
	if _, err = q.exec("delete from service_monitors where id=?", id); err != nil {
		return nil, err
	}
	return object{"id": id}, q.audit("service_monitor.delete", "service_monitor", id, nil)
}

func (q *request) preserveMonitorIncidents(id string) error {
	postgres := q.api.Database.Dialect == "postgres"
	if postgres {
		if _, err := q.rows("select id from service_log_sources where monitor_id=? order by id for update", id); err != nil {
			return err
		}
	}
	const rootsFrom = " from service_monitor_events e join service_log_sources l on l.id=e.location_id where l.monitor_id=? and e.host_event_id=e.id"
	roots, err := q.rows("select e.id,e.created_at,l.server_id"+rootsFrom+" order by l.server_id,e.id", id)
	if err != nil || len(roots) == 0 {
		return err
	}
	if postgres {
		// Collectors take location locks before outage locks, including locations
		// to which we might move a recovery event.
		const hosts = "select l.server_id" + rootsFrom
		if _, err = q.rows("select id from service_log_sources where monitor_id<>? and server_id in ("+hosts+") order by id for update", id, id); err != nil {
			return err
		}
		if _, err = q.rows("select server_id from service_monitor_host_outages where server_id in ("+hosts+") order by server_id for update", id); err != nil {
			return err
		}
	}
	for _, root := range roots {
		members, err := q.rows("select e.id,l.id as location,m.id as monitor,m.project_id"+incidentEvent+
			"where "+visibleIncident+" and e.host_event_id=? and e.kind='UNREACHABLE' and l.server_id=? and l.monitor_id<>? and l.removed_at is null order by e.created_at,e.id limit 1", root["id"], root["server_id"], id)
		if err != nil {
			return err
		}
		if len(members) == 0 {
			continue
		}
		if err = q.transferMonitorIncident(id, root, members[0]); err != nil {
			return err
		}
	}
	return nil
}

func (q *request) transferMonitorIncident(monitor string, root, successor object) error {
	cases, err := q.rows("update incident_cases set anchor_id=? where anchor_id=? returning id", successor["id"], root["id"])
	if err != nil {
		return err
	}
	if len(cases) > 0 {
		href := "#/service-management/" + field(successor, "monitor") + "?locationId=" + url.QueryEscape(field(successor, "location")) + "&eventId=" + url.QueryEscape(field(successor, "id"))
		if _, err = q.exec("update operations_notices set project_id=?,href=? where event_key like ?", successor["project_id"], href, field(cases[0], "id")+"/%"); err != nil {
			return err
		}
	}
	if _, err = q.exec("update service_monitor_notices set event_id=?,delivered_at=coalesce(delivered_at,?) where event_id=?", successor["id"], root["created_at"], root["id"]); err != nil {
		return err
	}
	if _, err = q.exec("update service_monitor_host_outages set event_id=? where server_id=? and event_id=?", successor["id"], root["server_id"], root["id"]); err != nil {
		return err
	}
	if _, err = q.exec(`update service_monitor_events set kind='HOST_RECOVERED',location_id=?,instances_json='[]'
		where host_event_id=? and location_id in (select id from service_log_sources where monitor_id=?) and kind in ('RECOVERED','HOST_RECOVERED')`, successor["location"], root["id"], monitor); err != nil {
		return err
	}
	_, err = q.exec("update service_monitor_events set host_event_id=? where host_event_id=?", successor["id"], root["id"])
	return err
}
