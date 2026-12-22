package control

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"
)

type historyQuery struct{ fields, extra, project, level, at string }

const eventLocation = `m.id as "monitorId",m.name as "monitorName",l.id as "locationId",h.id as "serverId",h.name as "serverName",l.type,m.project_id as "projectId",m.project_label as "projectName",m.service_id as "serviceId",m.service_label as "serviceName"`
const eventFields = `e.id as "eventId",e.kind,e.status,e.level,e.message,e.created_at as "eventAt",` + eventLocation

var noticeHistory = map[string]historyQuery{
	"user_notifications": {
		fields:  `e.task_id as "taskId",e.project_id as "projectId",p.name as "projectName",e.service_id as "serviceId",s.name as "serviceName",e.environment_id as "environmentId",env.name as "environmentName",e.status,e.stage,e.summary_json,mail.status as "mailStatus",mail.attempts as "mailAttempts",mail.error as "mailReason",case when mail.status='PENDING' then mail.available_at end as "mailNextAt"`,
		extra:   `left join services s on s.id=e.service_id left join environments env on env.id=e.environment_id left join notification_mail mail on mail.notification_id=n.id`,
		project: "e.project_id=?", level: "e.level", at: "n.created_at",
	},
	"operations_notices": {fields: `case when n.event_key like 'flow-result:%' then 'FLOW' else 'OPERATIONS' end as stage,'' as status,n.title,n.message,n.href,n.project_id as "projectId",p.name as "projectName",fr.value_json as flow_members`, project: "n.project_id=?", level: "n.level", at: "n.created_at"},
	"address_probe_alert_receipts": {fields: `'ADDRESS_PROBE' as stage,e.kind as status,p.id as "projectId",p.name as "projectName",s.id as "serviceId",s.name as "serviceName",e.address_id as "addressId",e.address_name as "addressName",e.location_name as "locationName",e.revision,e.checked_at as "checkedAt",e.first_failure_at as "firstFailureAt",e.http_status as "httpStatus",e.failure_kind as "failureKind",e.certificate_expires_at as "certificateExpiresAt"`,
		project: "p.id=?", level: "e.level", at: "n.created_at"},
	"mount_capacity_notices": {fields: `'MOUNT_CAPACITY' as stage,e.kind as status,e.mount,e.used_percent as "usedPercent",e.available_bytes as "availableBytes",s.id as "serverId",s.name as "serverName"`, level: "case when e.kind='LOW' then 'WARNING' else 'NORMAL' end", at: "e.created_at"},
	"service_monitor_notices": {fields: `'SERVICE_MONITOR' as stage,` + eventFields + `,e.host_event_id as root,case when m.id is not null then 1 else 0 end as direct,owner.username as handler,ic.latest_note as note,ic.latest_task as task,ic.reviewed_at as reviewed,o.event_id as active`,
		extra: `left join service_monitor_host_outages o on o.event_id=e.host_event_id left join incident_cases ic on ic.anchor_id=e.host_event_id left join users owner on owner.id=ic.owner_id`,
		level: "e.level", at: "coalesce(n.delivered_at,e.created_at)"},
}

// Only fields meant for the client are copied into nested payloads.
func noticeFields(row object, names ...string) object {
	out := object{}
	for _, name := range names {
		out[name] = row[name]
	}
	return out
}
func (q *request) notificationHistory() (any, error) {
	params := q.URL.Query()
	project, level, unread := params.Get("projectId"), params.Get("level"), params.Get("unread")
	if project != "" {
		if _, err := uuid.Parse(project); err != nil {
			return nil, reject(400, "项目标识无效")
		}
	}
	if level != "" && !slices.Contains(noticeLevels, level) || unread != "" && unread != "true" && unread != "false" {
		return nil, reject(400, "通知筛选条件无效")
	}
	sources, err := q.visibleInboxes()
	if err != nil {
		return nil, err
	}
	total, err := q.unreadNotificationCount(sources)
	if err != nil {
		return nil, err
	}
	rows := []object{}
	for _, src := range sources {
		h := noticeHistory[src.table]
		if src.table == "service_monitor_notices" && q.monitorProjects() {
			h.project = "(m.project_id=? or exists(" + q.visibleNoticeMembers() + " and mm.project_id=?))"
		}
		if src.table == "operations_notices" && !q.api.Plan.Has("flows") {
			h.fields = `'OPERATIONS' as stage,'' as status,n.title,n.message,n.href,n.project_id as "projectId"`
			h.project = ""
		}
		if project != "" && h.project == "" {
			continue
		}
		statement := `select n.id,n.read_at as "readAt",` + h.at + ` as "createdAt",` + h.level + ` as level,` + h.fields + src.from(h.extra)
		args := src.args
		if project != "" {
			statement += " and " + h.project
			args = append(args, project)
			if src.table == "service_monitor_notices" {
				args = append(args, project)
			}
		}
		if level != "" {
			statement += " and " + h.level + "=?"
			args = append(args, level)
		}
		switch unread {
		case "true":
			statement += " and n.read_at is null"
		case "false":
			statement += " and n.read_at is not null"
		}
		found, e := q.rows(statement+" order by "+h.at+" desc,n.id desc limit 200", args...)
		if e != nil {
			return nil, e
		}
		rows = append(rows, found...)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a["createdAt"] != b["createdAt"] {
			return a["createdAt"].(int64) > b["createdAt"].(int64)
		}
		return field(a, "id") > field(b, "id")
	})
	rows = rows[:min(len(rows), 200)]
	members, err := q.noticeIncidentMembers(rows, project)
	if err != nil {
		return nil, err
	}
	items := make([]object, 0, len(rows))
	for _, r := range rows {
		item := noticeFields(r, "id", "readAt", "createdAt", "stage", "status", "level", "taskId", "projectId", "projectName", "serviceId", "serviceName", "environmentId", "environmentName", "mailStatus")
		if r["mailStatus"] != nil {
			for _, f := range []string{"mailAttempts", "mailReason", "mailNextAt"} {
				item[f] = r[f]
			}
		}
		switch r["stage"] {
		case "SERVICE_MONITOR":
			affected := members[field(r, "root")]
			if len(affected) == 0 && (r["direct"] != int64(1) || project != "" && r["projectId"] != project) {
				continue
			}
			renderMonitorNotice(item, r, affected)
		case "ADDRESS_PROBE":
			details := noticeFields(r, "addressId", "addressName", "locationName", "revision", "checkedAt", "firstFailureAt", "httpStatus", "failureKind", "certificateExpiresAt")
			details["kind"] = r["status"]
			item["addressProbe"] = details
		case "MOUNT_CAPACITY":
			details := noticeFields(r, "mount", "usedPercent", "availableBytes", "serverId", "serverName")
			details["kind"] = r["status"]
			item["capacity"] = details
		case "FLOW", "OPERATIONS":
			if r["stage"] == "FLOW" {
				var members []flowNoticeMember
				if err = json.Unmarshal([]byte(field(r, "flow_members")), &members); err != nil {
					return nil, err
				}
				item["runs"] = members
				item["projectName"] = teamHistoryLabel(field(r, "projectName"))
			}
			for _, key := range []string{"title", "message", "href"} {
				item[key] = r[key]
			}
		default:
			var summary object
			if err = json.Unmarshal([]byte(field(r, "summary_json")), &summary); err != nil {
				return nil, err
			}
			item["summary"] = summary
		}
		items = append(items, item)
	}
	return object{"items": items, "unreadCount": total}, nil
}

func (q *request) noticeIncidentMembers(rows []object, project string) (map[string][]object, error) {
	groups := map[string][]object{}
	args := []any{}
	for _, r := range rows {
		if root := field(r, "root"); root != "" {
			if _, seen := groups[root]; !seen {
				groups[root] = nil
				args = append(args, root)
			}
		}
	}
	if len(args) == 0 {
		return groups, nil
	}
	sql := `select * from (select ` + eventFields + `,e.host_event_id as root,row_number() over(partition by e.host_event_id,l.id order by e.created_at,e.id) as ordinal
        ` + q.incidentFrom() + `where e.kind='UNREACHABLE' and e.host_event_id in (` + strings.TrimSuffix(strings.Repeat("?,", len(args)), ",") + ")"
	if project != "" {
		sql += " and m.project_id=?"
		args = append(args, project)
	}
	members, err := q.rows(sql+`) members where ordinal=1 order by "monitorName","locationId"`, args...)
	for _, m := range members {
		root := field(m, "root")
		groups[root] = append(groups[root], m)
	}
	return groups, err
}
func renderMonitorNotice(item, r object, members []object) {
	event := r
	if len(members) > 0 {
		selected := members[0]
		locations := make([]object, 0, len(members))
		for _, m := range members {
			if m["locationId"] == r["locationId"] {
				selected = m
			}
			locations = append(locations, noticeFields(m, "eventId", "locationId", "monitorId", "monitorName", "projectId", "projectName", "serviceId", "type"))
		}
		if r["kind"] == "HOST_RECOVERED" || r["locationId"] != selected["locationId"] {
			event = selected
		}
		incident := noticeFields(r, "serverId", "serverName", "handler", "note", "task", "reviewed")
		incident["status"] = "UNREACHABLE"
		if r["level"] == "NORMAL" {
			incident["status"] = "RECOVERED"
		}
		incident["active"] = r["active"] != nil
		incident["affectedLocations"] = locations
		item["hostIncident"] = incident
	}
	for _, key := range []string{"projectId", "projectName", "serviceId", "serviceName"} {
		item[key] = event[key]
	}
	nested := noticeFields(event, "kind", "status", "level", "message", "serverId", "serverName", "locationId", "monitorId", "monitorName", "type", "serviceId", "projectId", "projectName")
	nested["id"] = event["eventId"]
	nested["createdAt"] = event["eventAt"]
	item["monitorEvent"] = nested
}
