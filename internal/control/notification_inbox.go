package control

import (
	"github.com/go-chi/chi/v5"
	"strings"
)

// List, count and read operations share the same recipient and resource filters.
type inboxSource struct{ table, joins, scope string }

func (s inboxSource) from(extraJoins string) string {
	return " from " + s.table + " n " + s.joins + " " + extraJoins + " where n.user_id=? " + s.scope
}

const visibleNoticeMembers = `select 1 from service_monitor_events member join service_log_sources ml on ml.id=member.location_id join service_monitors mm on mm.id=ml.monitor_id join servers mh on mh.id=ml.server_id left join projects mp on mp.id=mm.project_id left join services ms on ms.id=mm.service_id where member.kind='UNREACHABLE' and member.host_event_id=e.host_event_id and mp.deleted_at is null and ms.archived_at is null`

var inboxes = []inboxSource{
	{"user_notifications", `join notification_events e on e.id=n.event_id join projects p on p.id=e.project_id `, `and p.deleted_at is null`},
	{"service_monitor_notices", `join service_monitor_events e on e.id=n.event_id join service_log_sources l on l.id=e.location_id join service_monitors m on m.id=l.monitor_id join servers h on h.id=l.server_id left join projects p on p.id=m.project_id left join services s on s.id=m.service_id `, `and ((p.deleted_at is null and s.archived_at is null) or exists(` + visibleNoticeMembers + `))`},
	{"address_probe_alert_receipts", `join address_probe_alert_events e on e.id=n.event_id join service_addresses a on a.id=e.address_id join services s on s.id=a.service_id join projects p on p.id=s.project_id `, `and p.deleted_at is null and s.archived_at is null`},
	{"mount_capacity_notices", `join mount_capacity_events e on e.id=n.event_id join servers s on s.id=e.server_id `, ``},
	{"operations_notices", `left join projects p on p.id=n.project_id `, `and p.deleted_at is null`},
}

func (q *request) unreadNotificationCount() (int, error) {
	var counts []string
	var args []any
	for _, src := range inboxes {
		counts = append(counts, "select count(*) as total"+src.from("")+" and n.read_at is null")
		args = append(args, q.user.ID)
	}
	var total int
	err := q.row("select sum(total) from ("+strings.Join(counts, " union all ")+") inbox", args...).Scan(&total)
	return total, err
}

func (a *API) notificationInbox(r chi.Router) {
	a.route(r, "GET", "notifications/smtp", 200, admin, (*request).smtpSettings)
	a.route(r, "PUT", "notifications/smtp", 200, admin, (*request).configureSMTP)
	a.direct(r, "POST", "notifications/smtp/test", 201, admin, (*request).verifySMTP)
	a.direct(r, "POST", "notifications/email/verify-request", 201, signed, (*request).requestEmailCode)
	a.direct(r, "POST", "notifications/email/verify-confirm", 201, signed, (*request).confirmEmailCode)
	a.route(r, "GET", "notifications/preferences", 200, signed, (*request).noticePreferences)
	a.route(r, "PUT", "notifications/preferences", 200, signed, (*request).saveNoticePreferences)
	a.route(r, "GET", "notifications/subscriptions", 200, signed, (*request).noticeSubscriptions)
	a.route(r, "PUT", "notifications/subscriptions", 200, signed, (*request).saveNoticeSubscriptions)
	a.route(r, "GET", "notifications", 200, signed, (*request).notificationHistory)
	a.route(r, "GET", "notifications/unread-count", 200, signed, func(q *request) (any, error) {
		n, err := q.unreadNotificationCount()
		return object{"unreadCount": n}, err
	})
	for _, path := range []string{"notifications/read-all", "notifications/{id}/read"} {
		a.route(r, "PATCH", path, 200, signed, func(q *request) (any, error) {
			id := chi.URLParam(q.Request, "id")
			if id != "" {
				if _, e := resourceParam(q, "id"); e != nil {
					return nil, e
				}
			}
			at := now()
			var changed int64
			for _, src := range inboxes {
				selectIDs := "select n.id" + src.from("")
				args := []any{q.user.ID}
				if id != "" {
					selectIDs += " and n.id=?"
					args = append(args, id)
					var exists bool
					if e := q.row("select exists("+selectIDs+")", args...).Scan(&exists); e != nil {
						return nil, e
					}
					if !exists {
						continue
					}
				}
				result, e := q.exec("update "+src.table+" set read_at=? where read_at is null and id in ("+selectIDs+")", append([]any{at}, args...)...)
				if e != nil {
					return nil, e
				}
				n, e := result.RowsAffected()
				if e != nil {
					return nil, e
				}
				changed += n
				if id != "" {
					if n > 0 {
						return success(), q.audit("notification.read", "notification", id, nil)
					}
					return success(), nil
				}
			}
			if id != "" {
				return nil, reject(404, "通知不存在")
			}
			if changed > 0 {
				return success(), q.audit("notification.read-all", "user", q.user.ID, object{"count": changed})
			}
			return success(), nil
		})
	}
}
