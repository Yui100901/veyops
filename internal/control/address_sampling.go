package control

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"time"

	"github.com/Yui100901/veyops/internal/addressprobe"
	"github.com/Yui100901/veyops/internal/catalog"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
)

const probeRows = `select a.id,a.name,a.url,a.binding_json,a.binding_server_id,h.host,s.id as service,p.id as project,
 b.enabled,b.server_id,b.revision,b.next_at,b.lease,b.lease_until,b.interval_seconds,b.failure_threshold,b.certificate_days,b.current_json,observer.name as observer
 from address_probes b join service_addresses a on a.id=b.address_id join services s on s.id=a.service_id join projects p on p.id=s.project_id
 left join servers h on h.id=a.binding_server_id left join servers observer on observer.id=b.server_id
 where p.deleted_at is null and p.id<>? and s.archived_at is null and s.slug<>'_veyops_artifacts' and b.enabled=1`

type addressClaim struct {
	id, url, lease, host string
	revision             int64
	target               sshTarget
}

func probeURL(r object) string {
	return catalog.ResolveServiceAddress(field(r, "url"), field(r, "binding_server_id"), field(r, "binding_json"), field(r, "host"))
}
func (q *request) claimAddressSamples(at int64) ([]addressClaim, error) {
	var batch []addressClaim
	_, err := q.jobTransaction(func() (any, error) {
		if _, e := q.exec("update address_probe_guard set id=1 where id=1"); e != nil {
			return nil, e
		}
		r, e := q.exec("update address_probe_guard set next_prune_at=? where id=1 and next_prune_at<=?", at+60000, at)
		if e != nil {
			return nil, e
		}
		if n, e := r.RowsAffected(); e != nil {
			return nil, e
		} else if n == 1 {
			removed, e := q.exec("delete from address_probe_samples where id in (select id from address_probe_samples where checked_at<? order by checked_at,id limit 500)", at-30*86400000)
			if e != nil {
				return nil, e
			}
			if n, e := removed.RowsAffected(); e != nil {
				return nil, e
			} else if n == 500 {
				if _, e = q.exec("update address_probe_guard set next_prune_at=? where id=1", at+5000); e != nil {
					return nil, e
				}
			}
		}
		slots, e := q.rows("select slot from address_probe_slots where lease_until<=? order by slot", at)
		if e != nil {
			return nil, e
		}
		for _, slot := range slots {
			rows, e := q.rows(probeRows+` and b.next_at<=? and b.lease_until<=? and not exists(select 1 from address_probe_slots busy where busy.lease_until>? and (busy.address_id=a.id or busy.server_id=b.server_id)) order by b.next_at,a.id limit 1`, systemProject, at, at, at)
			if e != nil || len(rows) == 0 {
				return nil, e
			}
			row := rows[0]
			c := addressClaim{id: field(row, "id"), url: probeURL(row), lease: uuid.NewString(), host: field(row, "server_id"), revision: row["revision"].(int64)}
			if c.host != "" {
				ts, e := q.sshTargets([]string{c.host})
				var p *problem
				if e != nil && !errors.As(e, &p) {
					return nil, e
				}
				if len(ts) == 1 {
					allowed, e := q.inspectionHostAllowed(ts[0], true)
					if e != nil {
						return nil, e
					}
					if allowed {
						c.target = ts[0]
					}
				}
			}
			r, e := q.exec("update address_probes set lease=?,lease_until=? where address_id=? and revision=? and enabled=1 and lease_until<=?", c.lease, at+45000, c.id, c.revision, at)
			if e != nil {
				return nil, e
			}
			if n, e := r.RowsAffected(); e != nil {
				return nil, e
			} else if n != 1 {
				continue
			}
			if _, e = q.exec("update address_probe_slots set address_id=?,server_id=?,lease=?,lease_until=? where slot=?", c.id, row["server_id"], c.lease, at+45000, slot["slot"]); e != nil {
				return nil, e
			}
			batch = append(batch, c)
		}
		return nil, nil
	})
	return batch, err
}

func (q *request) currentProbe(c addressClaim, at int64, lock bool) (object, error) {
	sql := probeRows + " and a.id=? and b.revision=? and b.lease=? and b.lease_until>?"
	if lock && q.api.Database.Dialect == "postgres" {
		sql += " for update of a,b"
	}
	rows, e := q.rows(sql, systemProject, c.id, c.revision, c.lease, at)
	if e != nil || len(rows) == 0 {
		return nil, e
	}
	if field(rows[0], "server_id") != c.host || probeURL(rows[0]) != c.url {
		return nil, nil
	}
	return rows[0], nil
}
func (q *request) readProbe(c addressClaim) (addressprobe.Result, error) {
	return q.readAddressAt(c, func() (bool, error) { r, e := q.currentProbe(c, now(), false); return r != nil, e })
}
func (q *request) readAddressAt(c addressClaim, valid func() (bool, error)) (addressprobe.Result, error) {
	unknown := addressprobe.Result{Status: "UNKNOWN", Category: "LOCATION"}
	ctx, cancel := context.WithTimeout(q.Context(), 12*time.Second)
	defer cancel()
	if c.host == "" {
		ok, e := valid()
		if e != nil || !ok {
			return unknown, e
		}
		return q.api.probeAddress(ctx, c.url), nil
	}
	if c.target.ID == "" {
		return unknown, nil
	}
	release, e := q.api.Connections.Acquire(ctx, net.JoinHostPort(c.target.Host, strconv.Itoa(c.target.Port)), false)
	if e != nil {
		return unknown, nil
	}
	defer release()
	ok, e := valid()
	if e != nil || !ok {
		return unknown, e
	}
	allowed, e := q.inspectionHostAllowed(c.target, true)
	if e != nil || !allowed {
		return unknown, e
	}
	arg, ok := addressprobe.RemoteArgument(c.url)
	if !ok {
		return addressprobe.Result{Status: "UNKNOWN", Category: "POLICY"}, nil
	}
	var out probeOutput
	e = q.withDockerSSH(ctx, c.target, func(cl *transport.SSHClient) error {
		s, e := cl.NewSession()
		if e != nil {
			return e
		}
		defer s.Close()
		s.Stdout = &out
		s.Stderr = io.Discard
		return s.Run("python3 -I -c " + shellArgument(addressprobe.RemoteProgram) + " " + shellArgument(arg) + " trace")
	})
	if e != nil {
		return unknown, nil
	}
	result, ok := addressprobe.RemoteResult(out.String(), c.url)
	if !ok {
		return unknown, nil
	}
	return result, nil
}

func (q *request) finishProbe(c addressClaim, v addressprobe.Result, at int64) error {
	_, err := q.jobTransaction(func() (any, error) {
		if _, e := q.exec("update address_probe_guard set id=1 where id=1"); e != nil {
			return nil, e
		}
		if _, e := q.exec("update address_probe_slots set address_id=null,server_id=null,lease=null,lease_until=0 where lease=?", c.lease); e != nil {
			return nil, e
		}
		row, e := q.currentProbe(c, at, true)
		if e != nil || row == nil {
			return nil, e
		}
		location := "管理端"
		if c.host != "" {
			location = field(row, "observer")
			if location == "" {
				location = "已停用的探测位置"
			}
			ok, e := q.inspectionHostAllowed(c.target, true)
			if e != nil {
				return nil, e
			}
			if !ok {
				v = addressprobe.Result{Status: "UNKNOWN", Category: "LOCATION"}
			}
		}
		var prior object
		if row["current_json"] != nil {
			prior, e = parseObject(row["current_json"])
			if e != nil {
				return nil, e
			}
			if prior["revision"] != float64(c.revision) || prior["url"] != c.url || prior["serverId"] != row["server_id"] {
				prior = nil
			}
		}
		var failure, success any = prior["failureSince"], prior["lastSuccessAt"]
		switch v.Status {
		case "UP":
			failure = nil
			success = at
		case "DOWN":
			if failure == nil {
				failure = at
			}
		}
		var latency any = v.Latency
		if v.Category == "LOCATION" {
			latency = nil
		}
		sample := object{"status": v.Status, "category": v.Category, "httpStatus": v.HTTP, "certExpiresAt": v.Expiry, "latencyMs": latency, "trace": v.Trace, "failureSince": failure, "lastSuccessAt": success, "checkedAt": at, "locationName": location, "revision": c.revision, "serverId": row["server_id"], "url": c.url, "certificateWarningDays": row["certificate_days"]}
		raw := encode(sample)
		r, e := q.exec("update address_probes set current_json=?,next_at=?,lease=null,lease_until=0 where address_id=? and enabled=1 and revision=? and lease=?", raw, at+1000*row["interval_seconds"].(int64), c.id, c.revision, c.lease)
		if e != nil {
			return nil, e
		}
		if n, e := r.RowsAffected(); n != 1 || e != nil {
			return nil, e
		}
		if _, e = q.exec("insert into address_probe_samples(id,address_id,revision,checked_at,sample_json) values(?,?,?,?,?)", uuid.NewString(), c.id, c.revision, at, raw); e != nil {
			return nil, e
		}
		return nil, q.probeAlerts(c, v, row, location, at)
	})
	return err
}

func (a *API) SampleDueAddresses(ctx context.Context, at int64) error {
	for ctx.Err() == nil {
		batch, e := a.recoveryRequest(ctx).claimAddressSamples(at)
		if e != nil || len(batch) == 0 {
			return e
		}
		var workers errgroup.Group
		for _, c := range batch {
			workers.Go(func() error {
				q := a.recoveryRequest(ctx)
				reading, e := q.readProbe(c)
				if e != nil {
					return e
				}
				return q.finishProbe(c, reading, now())
			})
		}
		if e = workers.Wait(); e != nil {
			return e
		}
		at = now()
	}
	return ctx.Err()
}
