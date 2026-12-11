package control

import (
	"bytes"
	"context"
	"errors"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
	"io"
	"net"
	"strconv"
	"time"
)

type hostClaim struct {
	ID, Lease, Prior   string
	Failures, Interval int64
	Target             sshTarget
}

func (q *request) dueHostSamples(at int64) ([]hostClaim, error) {
	var batch []hostClaim
	_, e := q.jobTransaction(func() (any, error) {
		if e := q.lockMonitorSettings(); e != nil {
			return nil, e
		}
		var enabled, slots int
		var interval int64
		if e := q.row("select enabled,interval_seconds,concurrency from monitor_settings where id=1").Scan(&enabled, &interval, &slots); e != nil || enabled == 0 {
			return nil, e
		}
		missing, e := q.rows("select s.id from servers s left join monitor_hosts m on m.server_id=s.id where s.is_active=1 and m.server_id is null order by s.id limit 100")
		if e != nil {
			return nil, e
		}
		for _, s := range missing {
			id := field(s, "id")
			if _, e = q.exec("insert into monitor_hosts(server_id,enabled,next_at,lease_until,failures) values(?,1,?,0,0) on conflict(server_id) do nothing", id, at+hostSampleOffset(id, interval)); e != nil {
				return nil, e
			}
		}
		var busy int
		if e = q.row("select count(*) from monitor_hosts where lease_until>?", at).Scan(&busy); e != nil || busy >= slots {
			return nil, e
		}
		rows, e := q.rows("select m.server_id,m.raw_json,m.failures from monitor_hosts m join servers s on s.id=m.server_id where s.is_active=1 and m.enabled=1 and m.next_at<=? and m.lease_until<=? order by m.next_at,m.server_id limit ?", at, at, slots-busy)
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			c, err := q.claimHostSample(field(r, "server_id"), field(r, "raw_json"), r["failures"].(int64), interval, at)
			if err != nil {
				return nil, err
			}
			batch = append(batch, c)
		}
		return nil, nil
	})
	return batch, e
}

// Both periodic and manual callers hold the monitor settings lock when claiming.
func (q *request) claimHostSample(id, prior string, failures, interval, at int64) (hostClaim, error) {
	c := hostClaim{ID: id, Prior: prior, Failures: failures, Interval: interval, Lease: uuid.NewString()}
	ts, err := q.sshTargets([]string{id})
	if err == nil {
		c.Target = ts[0]
	} else {
		var p *problem
		if !errors.As(err, &p) {
			return hostClaim{}, err
		}
	}
	_, err = q.exec("update monitor_hosts set lease=?,lease_until=?,attempt_at=? where server_id=?", c.Lease, at+hostLease.Milliseconds(), at, id)
	return c, err
}

const hostLease = 30 * time.Second

type metricOutput struct{ buf bytes.Buffer }

func (b *metricOutput) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > 512<<10 {
		return 0, errHostReading
	}
	return b.buf.Write(p)
}
func (q *request) sampleHost(ctx context.Context, t sshTarget) (*hostReading, error) {
	if t.ID == "" {
		return nil, errors.New("missing SSH target")
	}
	limited, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	release, e := q.api.Connections.Acquire(limited, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if e != nil {
		return nil, e
	}
	defer release()
	var out metricOutput
	e = q.withDockerSSH(limited, t, func(c *transport.SSHClient) error {
		s, e := c.NewSession()
		if e != nil {
			return e
		}
		defer s.Close()
		s.Stdout = &out
		s.Stderr = io.Discard
		return s.Run(linuxMetricCommand)
	})
	if e != nil {
		return nil, e
	}
	return linuxReading(out.buf.String())
}
func (q *request) commitHostSample(c hostClaim, r *hostReading, readErr error, at int64) error {
	_, e := q.jobTransaction(func() (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		if e := q.lockMonitorSettings(); e != nil {
			return nil, e
		}
		if c.Target.ID != "" {
			ts, e := q.sshTargets([]string{c.ID})
			if e != nil {
				var p *problem
				if !errors.As(e, &p) {
					return nil, e
				}
			}
			if len(ts) != 1 || dockerEndpoint(ts[0]) != dockerEndpoint(c.Target) {
				_, e = q.exec("update monitor_hosts set lease=null,lease_until=0 where server_id=? and lease=?", c.ID, c.Lease)
				return nil, e
			}
		}
		var raw, metrics, msg any
		failures := int64(0)
		if readErr != nil || r == nil {
			failures = min(c.Failures+1, 10)
			msg = "Linux 资源采集失败，请检查 SSH 和主机指标"
			if errors.Is(readErr, transport.ErrChangedHostKey) {
				msg = "SSH 主机指纹不匹配"
			} else if errors.Is(readErr, context.DeadlineExceeded) {
				msg = "SSH 资源采集超时或中断"
			}
		} else {
			raw = encode(r.hostCounters)
			metrics = encode(r.metrics(c.Prior, c.Interval))
		}
		next := at + c.Interval*1000*(1<<min(failures, 4))
		query := "update monitor_hosts set lease=null,lease_until=0,failures=?,error=?,raw_json=?,next_at=?"
		args := []any{failures, msg, raw, next}
		if metrics != nil {
			query += ",sampled_at=?,metrics_json=?"
			args = append(args, at, metrics)
		}
		ret, e := q.exec(query+" where server_id=? and lease=? and lease_until>? and enabled=1 and exists(select 1 from servers s where s.id=monitor_hosts.server_id and s.is_active=1)", append(args, c.ID, c.Lease, max(at, now()))...)
		if e != nil {
			return nil, e
		}
		n, e := ret.RowsAffected()
		if e != nil {
			return nil, e
		}
		if n == 0 {
			_, e = q.exec("update monitor_hosts set lease=null,lease_until=0 where server_id=? and lease in (?,?)", c.ID, c.Lease, "cancelled:"+c.Lease)
			return nil, e
		}
		if _, e = q.exec("insert into monitor_samples(id,server_id,at,raw_json,metrics_json) values(?,?,?,?,?)", uuid.NewString(), c.ID, at, raw, metrics); e != nil {
			return nil, e
		}
		if metrics != nil {
			return nil, q.recordCapacity(c, r, at)
		}
		return nil, nil
	})
	return e
}
func (a *API) SampleDueHosts(ctx context.Context, at int64) error {
	q := a.recoveryRequest(ctx)
	claims, e := q.dueHostSamples(at)
	if e != nil {
		return e
	}
	var jobs errgroup.Group
	for _, c := range claims {
		jobs.Go(func() error {
			q := a.recoveryRequest(ctx)
			r, e := q.sampleHost(ctx, c.Target)
			return q.commitHostSample(c, r, e, now())
		})
	}
	return jobs.Wait()
}
