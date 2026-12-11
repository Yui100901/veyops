package control

import (
	"context"
	"fmt"
)

// Validate the selected scheduler schemas during startup, before exposing a ready
// worker. Empty queues are valid. This check does not claim a slot or send mail.
func (a *API) CheckBackgroundModules(ctx context.Context, modules map[string]bool) error {
	checks := []struct{ name, query string }{
		{"address-sampling", `select p.next_at,g.next_prune_at,s.lease_until,h.checked_at,a.failures,e.revision,r.event_id
			from address_probes p cross join address_probe_guard g cross join address_probe_slots s cross join address_probe_samples h
			cross join address_probe_alert_state a cross join address_probe_alert_events e cross join address_probe_alert_receipts r where 1=0`},
		{"inspection-history", `select b.next_at,b.current_version,b.interval_minutes,g.owner,g.expires_at,p.id,h.identity_key,i.report_json,r.sampled_at,f.matches
			from configuration_baselines b cross join configuration_schedule_guard g cross join configuration_probe_guard p
			cross join configuration_probe_hosts h cross join configuration_inspections i cross join configuration_host_readings r
			cross join configuration_field_comparisons f where 1=0`},
		{"monitor-snapshots", `select settings.retention_days,s.at,h.raw_json from monitor_settings settings cross join monitor_samples s join monitor_hosts h on h.server_id=s.server_id where 1=0`},
		{"monitor-sampling", `select settings.retention_days,h.next_at,h.lease_until,s.raw_json from monitor_settings settings cross join monitor_hosts h join monitor_samples s on s.server_id=h.server_id where 1=0`},
		{"runtime-discovery", `select d.revision,d.next_at,d.suppressed,s.archived_at,h.is_active from service_runtime_discovery d join services s on s.id=d.service_id join servers h on h.id=d.server_id where 1=0`},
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
