package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
)

type measuredMount struct {
	capacityDisk
	Boot        string     `json:"boot"`
	Low         bool       `json:"low"`
	Notified    bool       `json:"notified"`
	Streak      int        `json:"streak"`
	Interrupted bool       `json:"interrupted"`
	Points      [][3]int64 `json:"points"`
}

func idEqual(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
func (q *request) recordCapacity(c hostClaim, r *hostReading, at int64) error {
	threshold, limit, raw := 90, 3, "[]"
	e := q.row("select used_percent,consecutive_samples,state_json from mount_capacity_hosts where server_id=?", c.ID).Scan(&threshold, &limit, &raw)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	var prior []measuredMount
	if e = json.Unmarshal([]byte(raw), &prior); e != nil {
		return e
	}
	old := map[string]measuredMount{}
	for _, s := range prior {
		old[s.Mount] = s
	}
	var suppressed bool
	if e = q.row("select exists(select 1 from maintenance_window_servers s join maintenance_windows w on w.id=s.window_id where s.server_id=? and w.starts_at<=? and w.ends_at>? and (w.ended_at is null or w.ended_at>?))", c.ID, at, at, at).Scan(&suppressed); e != nil {
		return e
	}
	states := []measuredMount{}
	seen := map[string]bool{}
	for _, d := range r.Disks {
		if seen[d.Mount] || d.Total <= 0 || d.Free > d.Total || d.Used > d.Total {
			continue
		}
		seen[d.Mount] = true
		prev, existed := old[d.Mount]
		identified := d.DeviceID != nil && d.MountID != nil
		sameSource := existed && prev.Boot == r.Boot && prev.Source == d.Source
		same := sameSource && prev.ReadOnly == d.ReadOnly && prev.MountKey == d.MountKey && idEqual(prev.MountID, d.MountID) && idEqual(prev.DeviceID, d.DeviceID)
		d.At = at
		s := measuredMount{capacityDisk: d, Boot: r.Boot, Interrupted: existed}
		if same || sameSource && (!identified || prev.MountID == nil || prev.DeviceID == nil) {
			s.Low = prev.Low
			s.Notified = prev.Notified
		}
		if same && identified && c.Prior != "" && prev.Total == d.Total && at > prev.At && at-prev.At <= 3*c.Interval*1000 {
			s.Interrupted = prev.Interrupted
			s.Streak = prev.Streak
			for _, p := range prev.Points {
				if p[0] >= at-6*3600000 {
					s.Points = append(s.Points, p)
				}
			}
		}
		if len(s.Points) == 0 || s.Points[len(s.Points)-1][0]/600000 != at/600000 {
			s.Points = append(s.Points, [3]int64{at, d.Used, d.Free})
		}
		if identified {
			if d.Percent >= threshold {
				s.Streak = min(limit, max(0, s.Streak)+1)
			} else {
				s.Streak = max(-limit, min(0, s.Streak)-1)
			}
			if s.Streak == limit || s.Streak == -limit {
				s.Low = s.Streak > 0
			}
		}
		if identified && !d.ReadOnly && !suppressed && s.Low != s.Notified {
			id := uuid.NewString()
			kind := "RECOVERED"
			if s.Low {
				kind = "LOW"
			}
			if _, e = q.exec("insert into mount_capacity_events(id,server_id,mount,kind,used_percent,available_bytes,created_at) values(?,?,?,?,?,?,?)", id, c.ID, d.Mount, kind, d.Percent, d.Free, at); e != nil {
				return e
			}
			users, e := q.rows("select id from users where status='ACTIVE'")
			if e != nil {
				return e
			}
			for _, u := range users {
				if _, e = q.exec("insert into mount_capacity_notices(id,event_id,user_id,read_at) values(?,?,?,null)", uuid.NewString(), id, u["id"]); e != nil {
					return e
				}
			}
			s.Notified = s.Low
		}
		states = append(states, s)
	}
	_, e = q.exec("insert into mount_capacity_hosts(server_id,used_percent,consecutive_samples,state_json) values(?,?,?,?) on conflict(server_id) do update set state_json=excluded.state_json", c.ID, threshold, limit, encode(states))
	return e
}
