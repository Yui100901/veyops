package control

import (
	"context"
	"fmt"
)

// Validate the selected scheduler schemas during startup, before exposing a ready
// worker. Empty queues are valid. This check does not claim a slot or send mail.
func (a *API) CheckBackgroundModules(ctx context.Context, modules map[string]bool) error {
	checks := []struct{ name, query string }{
		{"monitor-snapshots", `select settings.retention_days,s.at,h.raw_json from monitor_settings settings cross join monitor_samples s join monitor_hosts h on h.server_id=s.server_id where 1=0`},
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
