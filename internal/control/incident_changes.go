package control

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

//go:embed incident_changes.sql
var incidentChangesSQL string

var changeCursor = regexp.MustCompile(`^([0-9]{1,16})\.([0-9]{1,16})\.([drtx]-[a-f0-9-]{36})$`)

func (a *API) incidentChanges(r chi.Router) {
	a.route(r, "GET", "service-monitor-events/{id}/changes", 200, signed, func(q *request) (any, error) {
		id, e := resourceParam(q, "id")
		if e != nil {
			return nil, e
		}
		v := q.URL.Query()
		minutes := 30
		if v.Has("minutes") {
			minutes, e = strconv.Atoi(v.Get("minutes"))
		}
		scope := "service"
		if v.Has("scope") {
			scope = v.Get("scope")
		}
		if e != nil || !slices.Contains([]int{10, 30, 120, 1440}, minutes) || (scope != "host" && scope != "service") {
			return nil, reject(400, "时间窗或范围无效")
		}
		includeHost := 0
		if scope == "host" {
			if q.user.Role == "VIEWER" {
				return nil, reject(403, "主机范围需要运维权限")
			}
			includeHost = 1
		}
		events, e := q.rows("select e.created_at,e.instances_json,l.server_id,l.type,l.id as location,m.project_id,m.service_id"+q.incidentFrom()+"where "+visibleIncident+" and e.id=?", id)
		if e != nil {
			return nil, e
		}
		if len(events) == 0 {
			return nil, reject(404, "告警已不可用")
		}
		event := events[0]
		var instances []struct{ ID string }
		if e = json.Unmarshal([]byte(field(event, "instances_json")), &instances); e != nil {
			return nil, e
		}
		observed := []string{}
		for _, inst := range instances {
			if inst.ID != "" {
				observed = append(observed, inst.ID)
			}
		}
		at := event["created_at"].(int64)
		window := int64(minutes) * 60000
		from, to := at-window, min(at+window, now())
		query := strings.Replace(incidentChangesSQL, "/* instance list */", q.listParam(), 1)
		args := []any{from, to, includeHost, event["server_id"], event["project_id"], event["service_id"], event["location"], id, event["type"], encode(observed)}
		if c := v.Get("cursor"); c != "" {
			m := changeCursor.FindStringSubmatch(c)
			if m == nil {
				return nil, reject(400, "时间线游标无效")
			}
			end, _ := strconv.ParseInt(m[1], 10, 64)
			last, _ := strconv.ParseInt(m[2], 10, 64)
			if end > to || end < from || last > end || last < from {
				return nil, reject(400, "时间线游标无效")
			}
			to = end
			args[1] = to
			args = append(args, last, last, m[3])
			query += " AND (at<? OR (at=? AND key<?))"
		}
		rows, e := q.rows(query+" ORDER BY at DESC,key DESC LIMIT 26", args...)
		if e != nil {
			return nil, e
		}
		var next any
		if len(rows) > 25 {
			rows = rows[:25]
			next = fmt.Sprintf("%d.%v.%s", to, rows[24]["at"], field(rows[24], "key"))
		}
		var audits []object
		if q.user.Role == "ADMIN" {
			audits, e = q.changeAudits(rows)
			if e != nil {
				return nil, e
			}
		}
		entries := []object{}
		for _, r := range rows {
			item := object{}
			for _, k := range []string{"key", "kind", "relation", "at", "started", "finished", "origin", "actor", "target", "status"} {
				item[k] = r[k]
			}
			ref := field(r, "ref")
			switch {
			case r["kind"] == "FLOW":
				item["href"] = "#/tasks/flows/" + field(r, "project") + "/" + ref
			case strings.HasPrefix(field(r, "key"), "r-"):
				item["href"] = "#/service-management?serverId=" + url.QueryEscape(field(r, "host")) + "&type=" + url.QueryEscape(field(r, "type")) + "&instanceId=" + url.QueryEscape(field(r, "instance")) + "&operationId=" + url.QueryEscape(ref)
			default:
				item["href"] = "#/tasks/" + ref
			}
			evidence := []object{}
			for _, a := range audits {
				if a["ref"] == r["ref"] && (a["action"] != "config-file.result" || a["host"] == r["host"]) {
					evidence = append(evidence, object{"action": a["action"], "at": a["at"], "id": a["id"]})
				}
			}
			item["evidence"] = evidence
			entries = append(entries, item)
		}
		return object{"from": from, "to": to, "items": entries, "nextCursor": next}, nil
	})
}

func (q *request) changeAudits(rows []object) ([]object, error) {
	var tasks, operations, hosts []string
	for _, r := range rows {
		if task := field(r, "task"); task != "" {
			tasks = append(tasks, task)
		}
		if strings.HasPrefix(field(r, "key"), "r-") {
			operations = append(operations, field(r, "ref"))
			hosts = append(hosts, field(r, "host"))
		}
	}
	operationID, serverID := "json_extract(details_json,'$.operationId')", "json_extract(details_json,'$.serverId')"
	if q.api.Database.Dialect == "postgres" {
		operationID, serverID = "(details_json::jsonb ->> 'operationId')", "(details_json::jsonb ->> 'serverId')"
	}
	var audits []object
	if len(tasks) > 0 {
		var e error
		audits, e = q.rows("select action,created_at as at,id,resource_id as ref,"+serverID+" as host from audit_logs where resource_type='task' and resource_id in ("+q.listParam()+") and action in ('pipeline.run','deployment.rollback','operation_plan.run','command.execute','config-file.confirm','config-file.result','config-file.restore') order by created_at,id", encode(distinct(tasks)))
		if e != nil {
			return nil, e
		}
	}
	if len(operations) > 0 {
		r, e := q.rows("select action,created_at as at,id,"+operationID+" as ref,resource_id as host from audit_logs where resource_type='server' and resource_id in ("+q.listParam()+") and action like 'runtime_service.%' and "+operationID+" in ("+q.listParam()+") order by created_at,id", encode(distinct(hosts)), encode(distinct(operations)))
		if e != nil {
			return nil, e
		}
		audits = append(audits, r...)
	}
	return audits, nil
}
