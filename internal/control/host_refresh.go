package control

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (q *request) refreshHost() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	var claim hostClaim
	var waiting string
	var until int64
	_, err = q.write(operator, false, func(q *request) (any, error) {
		if err := q.lockMonitorSettings(); err != nil {
			return nil, err
		}
		var active bool
		if err := q.row("select exists(select 1 from servers where id=? and is_active=1)", id).Scan(&active); err != nil {
			return nil, err
		}
		if !active {
			return nil, reject(404, "服务器不存在或已停用")
		}
		if _, err := q.exec("insert into monitor_hosts(server_id,enabled,next_at,lease_until,failures) values(?,1,0,0,0) on conflict(server_id) do nothing", id); err != nil {
			return nil, err
		}
		var enabled, hostEnabled, interval, slots, failures, next, attempt int64
		var prior, lease string
		err := q.row(`select s.enabled,s.interval_seconds,s.concurrency,h.enabled,h.failures,h.next_at,coalesce(h.attempt_at,0),coalesce(h.raw_json,''),coalesce(h.lease,''),h.lease_until
    from monitor_hosts h cross join monitor_settings s where s.id=1 and h.server_id=?`, id).Scan(&enabled, &interval, &slots, &hostEnabled, &failures, &next, &attempt, &prior, &lease, &until)
		if err != nil {
			return nil, err
		}
		if enabled == 0 || hostEnabled == 0 {
			return nil, reject(409, "资源监控已关闭")
		}
		at := now()
		if lease != "" && until > at {
			waiting = lease
			return nil, nil
		}
		if next > at && (failures > 0 || prior != "" && at-attempt < interval*1000) {
			return nil, nil
		}
		var count int64
		if err = q.row("select count(*) from monitor_hosts where lease_until>?", at).Scan(&count); err != nil {
			return nil, err
		}
		if count >= slots {
			return nil, reject(409, "采集并发额度已满，请稍后刷新")
		}
		claim, err = q.claimHostSample(id, prior, failures, interval, at)
		return nil, err
	})
	if err != nil {
		return nil, err
	}
	if waiting != "" {
		if err = q.waitHostSample(id, waiting, until); err != nil {
			return nil, err
		}
	}
	if claim.Lease != "" {
		// Finish a claimed read even if the browser disconnects; other callers may be waiting on it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(q.Context()), hostLease)
		defer cancel()
		reader := q.api.recoveryRequest(ctx)
		sample, readErr := reader.sampleHost(ctx, claim.Target)
		if err := reader.commitHostSample(claim, sample, readErr, now()); err != nil {
			return nil, err
		}
	}
	return q.monitoredHost(id)
}

func (q *request) waitHostSample(id, lease string, until int64) error {
	deadline := time.NewTimer(min(time.Until(time.UnixMilli(until)), hostLease))
	defer deadline.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-q.Context().Done():
			return q.Context().Err()
		case <-deadline.C:
			return nil
		case <-ticker.C:
			var current string
			err := q.row("select coalesce(lease,'') from monitor_hosts where server_id=?", id).Scan(&current)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if current != lease {
				return nil
			}
		}
	}
}
