package control

import (
	"net/url"

	"github.com/Yui100901/veyops/internal/catalog"
)

// An association belongs to the delivery module. When that module is absent
// an old, linked monitor stays linked and dormant. A missing optional module
// must never turn a project monitor into a globally visible independent one.
func (q *request) monitorProjects() bool {
	return q.api.Plan.Has("delivery") && q.api.Plan.Has("projects")
}

// All locations, samplers, log readers and event lookups use the same active
// set. Independent installations only need the monitor's own identity and
// runtime. The two labels are optional display fields.
func (q *request) monitorView() string {
	return catalog.MonitorView(q.api.Plan.Has("monitor"), q.monitorProjects())
}

// Delivery services may open the monitor editor before a monitor exists.
func (q *request) monitorExists(id string) (bool, error) {
	query := "select exists(select 1 from " + q.monitorView() + " m where m.id=?"
	args := []any{id}
	if q.monitorProjects() && q.api.Plan.Has("monitor") {
		query += " union all select 1 from services s join projects p on p.id=s.project_id where s.id=? and s.archived_at is null and p.deleted_at is null"
		args = append(args, id)
	}
	var exists bool
	err := q.row(query+")", args...).Scan(&exists)
	return exists, err
}

func (q *request) resolveMonitorRefs(entries resourceEntries, ids []string) error {
	rows, err := q.rows("select m.id,m.name,m.revision,m.service_id,n.id as node_id from "+q.monitorView()+" m left join service_log_sources l on l.monitor_id=m.id and l.removed_at is null left join nodes n on n.server_id=l.server_id and n.state<>'REMOVED' where m.id in ("+q.listParam()+") order by m.id,l.server_id", encode(ids))
	if err != nil {
		return err
	}
	for _, r := range rows {
		id := field(r, "id")
		item := entries.get("MONITOR", id)
		item.fill(field(r, "name"), "ACTIVE", "#/service-management/"+url.PathEscape(id), r["revision"].(int64))
		item.relate("SERVICE", field(r, "service_id"))
		item.relate("NODE", field(r, "node_id"))
	}
	return nil
}
