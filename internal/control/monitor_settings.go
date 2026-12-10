package control

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"net/http"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
)

// The original sampler and its settings mutations lock the same singleton.
// Cancelled leases remain occupied until the old reader returns or times out.
func (q *request) lockMonitorSettings() error {
	_, err := q.exec("update monitor_settings set id=id where id=1")
	return err
}

const invalidateMonitorLease = "case when lease is null or lease='' or lease like 'cancelled:%' then lease else 'cancelled:'||lease end"

func hostSampleOffset(id string, seconds int64) int64 {
	digest := sha256.Sum256([]byte(id))
	return int64(binary.BigEndian.Uint32(digest[:4])) % (seconds * 1000)
}

func (a *API) monitorPolicies(r chi.Router) {
	a.route(r, "PATCH", "monitoring/settings", 200, admin, updateMonitorSettings)
	a.route(r, "PATCH", "monitoring/servers/{id}", 200, operator, updateMonitorHost)
	a.route(r, "GET", "monitoring/servers/{id}/capacity", 200, signed, func(q *request) (any, error) { return q.mountCapacity(false) })
	a.route(r, "PATCH", "monitoring/servers/{id}/capacity", 200, operator, func(q *request) (any, error) { return q.mountCapacity(true) })
}

func updateMonitorSettings(q *request) (any, error) {
	input, err := q.body("enabled", "intervalSeconds", "retentionDays", "concurrency")
	if err != nil {
		return nil, err
	}
	if err = q.lockMonitorSettings(); err != nil {
		return nil, err
	}
	current, err := q.monitorSettings()
	if err != nil {
		return nil, err
	}
	oldEnabled, oldInterval := current["enabled"], current["intervalSeconds"]
	if v := input["enabled"]; v != nil {
		enabled, ok := v.(bool)
		if !ok {
			return nil, reject(400, "监控开关必须为布尔值")
		}
		current["enabled"] = enabled
	}
	for _, rule := range []struct {
		key      string
		min, max int
	}{{"intervalSeconds", 15, 3600}, {"retentionDays", 1, 90}, {"concurrency", 1, 10}} {
		if v := input[rule.key]; v != nil {
			if !inRange(v, rule.min, rule.max, true) {
				return nil, reject(400, "监控设置超出允许范围")
			}
			current[rule.key] = int64(v.(float64))
		}
	}
	_, err = q.exec("update monitor_settings set enabled=?,interval_seconds=?,retention_days=?,concurrency=? where id=1", flag(current["enabled"].(bool)), current["intervalSeconds"], current["retentionDays"], current["concurrency"])
	if err != nil {
		return nil, err
	}
	if current["enabled"] == false && oldEnabled == true {
		if _, err = q.exec("update incident_snapshots set status='INTERRUPTED' where status='RUNNING'"); err != nil {
			return nil, err
		}
	}
	if current["enabled"] != oldEnabled || current["intervalSeconds"] != oldInterval {
		hosts, err := q.rows("select server_id from monitor_hosts order by server_id")
		if err != nil {
			return nil, err
		}
		start := now()
		for _, host := range hosts {
			id := field(host, "server_id")
			next := start + hostSampleOffset(id, current["intervalSeconds"].(int64))
			if _, err = q.exec("update monitor_hosts set raw_json=null,failures=0,error=null,next_at=?,lease="+invalidateMonitorLease+" where server_id=?", next, id); err != nil {
				return nil, err
			}
		}
	}
	return current, q.audit("monitoring.settings.update", "monitoring", "system", current)
}

func (q *request) monitoredHost(id string) (object, error) {
	rows, err := q.rows(latestHost+" and s.id=?", id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "服务器不存在或已停用")
	}
	cfg, err := q.monitorSettings()
	if err != nil {
		return nil, err
	}
	return latestHostView(rows[0], cfg, now(), false)
}

func updateMonitorHost(q *request) (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	input, err := q.body("enabled", "interfaceName")
	if err != nil {
		return nil, err
	}
	if err = q.lockMonitorSettings(); err != nil {
		return nil, err
	}
	host, err := q.monitoredHost(id)
	if err != nil {
		return nil, err
	}
	enabled := host["enabled"].(bool)
	if v := input["enabled"]; v != nil {
		ok := false
		enabled, ok = v.(bool)
		if !ok {
			return nil, reject(400, "监控开关必须为布尔值")
		}
	}
	nic := host["interfaceName"]
	if v, present := input["interfaceName"]; present {
		if v != nil {
			s, ok := v.(string)
			if !ok || utf8.RuneCountInString(s) > 64 {
				return nil, reject(400, "网卡名称无效")
			}
		}
		nic = v
	}
	_, err = q.exec("insert into monitor_hosts(server_id,enabled,next_at,lease_until,failures) values(?,1,0,0,0) on conflict(server_id) do nothing", id)
	if err != nil {
		return nil, err
	}
	query := "update monitor_hosts set enabled=?,interface_name=?"
	if !enabled && enabled != host["enabled"] {
		if _, err = q.exec("update incident_snapshots set status='INTERRUPTED' where status='RUNNING' and server_id=?", id); err != nil {
			return nil, err
		}
	}
	if enabled != host["enabled"] {
		query += ",raw_json=null,failures=0,error=null,next_at=0,lease=" + invalidateMonitorLease
	}
	if _, err = q.exec(query+" where server_id=?", flag(enabled), nic, id); err != nil {
		return nil, err
	}
	if err = q.audit("monitoring.server.update", "server", id, input); err != nil {
		return nil, err
	}
	return q.monitoredHost(id)
}

// Bound each write transaction so pruning a backlog releases the shared lock
// between batches. Retention is read again after acquiring each lock.
func (a *API) PruneMonitorSamples(ctx context.Context, at int64) error {
	h, err := http.NewRequestWithContext(ctx, "GET", "/", nil)
	if err != nil {
		return err
	}
	q := &request{api: a, Request: h}
	const batch = 1000
	for {
		more, err := q.jobTransaction(func() (any, error) {
			if err := q.lockMonitorSettings(); err != nil {
				return nil, err
			}
			var days int64
			if err := q.row("select retention_days from monitor_settings where id=1").Scan(&days); err != nil {
				return nil, err
			}
			cutoff := at - days*86400000
			result, err := q.exec("delete from monitor_samples where id in (select id from monitor_samples where at<? order by at,id limit ?)", cutoff, batch)
			if err != nil {
				return nil, err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return nil, err
			}
			_, err = q.exec("update monitor_hosts set sampled_at=null,raw_json=null,metrics_json=null where sampled_at<?", cutoff)
			return n == batch, err
		})
		if err != nil {
			return err
		}
		if more != true {
			return nil
		}
	}
}
