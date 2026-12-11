package control

import (
	"github.com/Yui100901/veyops/internal/addressprobe"
	"github.com/google/uuid"
)

func (q *request) probeAlerts(c addressClaim, v addressprobe.Result, row object, location string, at int64) error {
	rows, e := q.rows("select * from address_probe_alert_state where address_id=?", c.id)
	if e != nil {
		return e
	}
	var state object
	if len(rows) > 0 {
		revision := rows[0]["revision"].(int64)
		checked, _ := rows[0]["checked_at"].(int64)
		if revision > c.revision || revision == c.revision && checked >= at {
			return nil
		}
		if revision == c.revision {
			state = rows[0]
		}
	}
	var first any
	notified, cert := state["notified_failure_at"], state["notified_cert_expiry"]
	var failures int64
	threshold := row["failure_threshold"].(int64)
	if v.Status == "DOWN" {
		prior, _ := state["failures"].(int64)
		failures = min(prior+1, threshold)
		first = state["first_failure_at"]
		if first == nil {
			first = at
		}
	}
	down := failures >= threshold && notified == nil && first != nil
	up := v.Status == "UP" && notified != nil
	expiry := v.Status != "UNKNOWN" && v.Expiry != nil && v.Category != "TLS" && *v.Expiry > at && *v.Expiry-at <= row["certificate_days"].(int64)*86400000 && cert != *v.Expiry
	if down || up || expiry {
		var muted bool
		if c.host != "" {
			e = q.row("select exists(select 1 from maintenance_window_servers m join maintenance_windows w on w.id=m.window_id where m.server_id=? and w.starts_at<=? and w.ends_at>? and (w.ended_at is null or w.ended_at>?))", c.host, at, at, at).Scan(&muted)
			if e != nil {
				return e
			}
		}
		if !muted {
			deliver := func(kind, level string, since any) error {
				id := uuid.NewString()
				if _, e := q.exec("insert into address_probe_alert_events(id,address_id,revision,kind,level,checked_at,address_name,location_name,http_status,failure_kind,first_failure_at,certificate_expires_at) values(?,?,?,?,?,?,?,?,?,?,?,?)", id, c.id, c.revision, kind, level, at, row["name"], location, v.HTTP, v.Category, since, v.Expiry); e != nil {
					return e
				}
				users, e := q.rows("select id from users where status='ACTIVE' and role in ('ADMIN','OPERATOR','VIEWER')")
				if e != nil {
					return e
				}
				for _, u := range users {
					if _, e = q.exec("insert into address_probe_alert_receipts(id,event_id,user_id,created_at) values(?,?,?,?)", uuid.NewString(), id, u["id"], at); e != nil {
						return e
					}
				}
				return nil
			}
			if down {
				if e = deliver("FAILURE", "FAILURE", first); e != nil {
					return e
				}
				notified = first
			}
			if up {
				if e = deliver("RECOVERY", "NORMAL", notified); e != nil {
					return e
				}
				notified = nil
			}
			if expiry {
				if e = deliver("CERTIFICATE_EXPIRING", "WARNING", nil); e != nil {
					return e
				}
				cert = *v.Expiry
			}
		}
	}
	_, e = q.exec(`insert into address_probe_alert_state(address_id,revision,checked_at,failures,first_failure_at,notified_failure_at,notified_cert_expiry) values(?,?,?,?,?,?,?)
        on conflict(address_id) do update set revision=excluded.revision,checked_at=excluded.checked_at,failures=excluded.failures,first_failure_at=excluded.first_failure_at,notified_failure_at=excluded.notified_failure_at,notified_cert_expiry=excluded.notified_cert_expiry`, c.id, c.revision, at, failures, first, notified, cert)
	return e
}
