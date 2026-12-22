package catalog

// MonitorView filters before search ranking, aggregation, sampling or
// relationship expansion. Neither reduced path joins a project table.
func MonitorView(enabled, delivery bool) string {
	if !enabled {
		return `(select m.*,cast(null as text) as service_label,cast(null as text) as project_label,m.runtime_name as log_runtime from service_monitors m where 1=0)`
	}
	if !delivery {
		return `(select m.*,cast(null as text) as service_label,cast(null as text) as project_label,m.runtime_name as log_runtime from service_monitors m where m.project_id is null and m.service_id is null)`
	}
	return `(select m.*,s.name as service_label,p.name as project_label,
 case when m.project_id is null then m.runtime_name else s.runtime_name end as log_runtime
 from service_monitors m left join services s on s.id=m.service_id left join projects p on p.id=m.project_id
 where s.archived_at is null and p.deleted_at is null and ((m.project_id is null and m.service_id is null) or (p.id is not null and s.project_id=p.id)))`
}
