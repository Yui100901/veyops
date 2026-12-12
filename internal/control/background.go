package control

import (
	"context"
	"fmt"
)

// Validate the selected scheduler schemas during startup, before exposing a ready
// worker. Empty queues are valid. This check does not claim a slot or send mail.
func (a *API) CheckBackgroundModules(ctx context.Context, modules map[string]bool) error {
	checks := []struct{ name, query string }{
		{"address-sampling", `select b.revision,b.next_at,s.lease_until,g.next_prune_at,p.checked_at,a.notified_failure_at from address_probes b cross join address_probe_guard g cross join address_probe_slots s join address_probe_samples p on p.address_id=b.address_id join address_probe_alert_state a on a.address_id=b.address_id where 1=0`},
		{"inspection-history", `select b.group_id,b.next_at,b.version,g.expires_at,i.report_json from configuration_baselines b cross join configuration_schedule_guard g join configuration_inspections i on i.group_id=b.group_id where 1=0`},
		{"monitor-snapshots", `select settings.retention_days,s.at,h.raw_json from monitor_settings settings cross join monitor_samples s join monitor_hosts h on h.server_id=s.server_id where 1=0`},
		{"monitor-sampling", `select settings.retention_days,h.next_at,h.lease_until,s.raw_json from monitor_settings settings cross join monitor_hosts h join monitor_samples s on s.server_id=h.server_id where 1=0`},
		{"runtime-discovery", `select d.revision,d.next_at,d.suppressed,s.archived_at,h.is_active from service_runtime_discovery d join services s on s.id=d.service_id join servers h on h.id=d.server_id where 1=0`},
		{"service-sampling", `select o.lease_until,e.host_event_id,d.event_id,n.read_at from service_monitor_observations o join service_monitor_events e on e.location_id=o.location_id join service_monitor_deferred d on d.location_id=o.location_id join service_monitor_notices n on n.event_id=e.id where 1=0`},
		{"service-log-collector", `select s.next_at,s.lease_until,s.read_from,e.at,c.updated_at from service_log_sources s join service_log_entries e on e.source_id=s.id join service_log_streams c on c.source_id=s.id where 1=0`},
		{"service-protection-scheduler", `select c.next_at,c.cleanup_at,c.revision,j.snapshot_json,b.last_verified_at from service_protection_configs c join service_protection_jobs j on j.service_id=c.service_id join service_protection_copies b on b.service_id=c.service_id where 1=0`},
		{"operation-schedules", `select s.next_run_at,r.confirmation_expires_at,v.definition_json from operation_schedules s join operation_schedule_runs r on r.schedule_id=s.id join operation_plan_versions v on v.plan_id=s.source_id where 1=0`},
		{"external-jobs", `select j.wake_at,c.deadline,r.run_key,s.user_id from external_jobs j join external_cycles c on c.job_id=j.id join external_receipts r on r.job_id=j.id join external_subscriptions s on s.job_id=j.id where 1=0`},
		{"notification-mail", `select mail.lease_id,p.verified_at,n.event_id from notification_mail mail join user_notifications n on n.id=mail.notification_id join notification_preferences p on p.user_id=n.user_id where 1=0`},
	}
	for _, check := range checks {
		if !modules[check.name] {
			continue
		}
		rows, e := a.Database.QueryContext(ctx, check.query)
		if e != nil {
			return fmt.Errorf("initialize %s: %w", check.name, e)
		}
		if e = rows.Close(); e != nil {
			return e
		}
	}
	return nil
}
