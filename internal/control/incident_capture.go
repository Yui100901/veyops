package control

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/docker-manager/sdk/engine"
	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/hostsnapshot"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
)

const snapshotLeaseMs = 30000
const snapshotCommand = "exec python3 -I -S -"

type incidentClaim struct {
	ID, Host, Name string
	Started        int64
	Target         sshTarget
}

func (q *request) snapshotPolicy(host string) (enabled bool, concurrency int, err error) {
	var global, local int
	err = q.row("select m.enabled,coalesce(h.enabled,1),m.concurrency from monitor_settings m left join monitor_hosts h on h.server_id=? where m.id=1", host).Scan(&global, &local, &concurrency)
	return global == 1 && local == 1, min(concurrency, 3), err
}
func (q *request) reserveSnapshot(host string) (incidentClaim, error) {
	c := incidentClaim{ID: uuid.NewString(), Host: host}
	_, e := q.write(operator, false, func(q *request) (any, error) {
		if e := q.lockMonitorSettings(); e != nil {
			return nil, e
		}
		server, e := q.server(host)
		if e != nil {
			return nil, e
		}
		enabled, slots, e := q.snapshotPolicy(host)
		if e != nil {
			return nil, e
		}
		if !enabled {
			return nil, reject(409, "资源监控已关闭")
		}
		c.Started = now()
		var total, same int
		e = q.row("select count(*),count(case when server_id=? then 1 end) from incident_snapshots where finished_at is null and started_at>?", host, c.Started-snapshotLeaseMs).Scan(&total, &same)
		if e != nil {
			return nil, e
		}
		if same > 0 || total >= slots {
			return nil, reject(409, "现场采集中，请稍后重试")
		}
		c.Name = field(server, "name")
		if targets, err := q.sshTargets([]string{host}); err == nil {
			c.Target = targets[0]
		} else {
			var p *problem
			if !errors.As(err, &p) {
				return nil, err
			}
		}
		if _, e = q.exec("insert into incident_snapshots(id,server_id,server_name,started_at,status) values(?,?,?,?,'RUNNING')", c.ID, host, c.Name, c.Started); e != nil {
			return nil, e
		}
		if _, e = q.exec("delete from incident_snapshots where server_id=? and id not in(select id from incident_snapshots where server_id=? order by started_at desc,id limit 20)", host, host); e != nil {
			return nil, e
		}
		return nil, q.audit("monitor.incident.capture", "server", host, object{"snapshotId": c.ID})
	})
	return c, e
}

func (q *request) captureSnapshot() (any, error) {
	host, e := resourceParam(q, "host")
	if e != nil {
		return nil, e
	}
	claim, e := q.reserveSnapshot(host)
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(q.Context(), 24*time.Second)
	defer cancel()
	sample := q.readIncident(ctx, claim.Target)
	return q.finishSnapshot(claim, sample)
}

func (q *request) finishSnapshot(c incidentClaim, s *hostsnapshot.Sample) (any, error) {
	return q.write(operator, false, func(q *request) (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		if e := q.lockMonitorSettings(); e != nil {
			return nil, e
		}
		enabled, _, e := q.snapshotPolicy(c.Host)
		if e != nil {
			return nil, e
		}
		at := now()
		status := "FAILED"
		var payload any
		if !enabled || at-c.Started >= snapshotLeaseMs {
			status = "INTERRUPTED"
			s = nil
		} else if c.Target.ID != "" {
			ts, err := q.sshTargets([]string{c.Host})
			if err != nil {
				var p *problem
				if !errors.As(err, &p) {
					return nil, err
				}
			}
			if err != nil || dockerEndpoint(ts[0]) != dockerEndpoint(c.Target) {
				status = "INTERRUPTED"
				s = nil
			}
		}
		if s != nil {
			status = "SUCCESS"
			if len(s.Notes) > 0 {
				status = "PARTIAL"
			}
			payload = encode(s)
		}
		r, e := q.exec("update incident_snapshots set status=?,data_json=?,finished_at=? where id=? and server_id=? and started_at=? and status='RUNNING'", status, payload, at, c.ID, c.Host, c.Started)
		if e != nil {
			return nil, e
		}
		n, e := r.RowsAffected()
		if e != nil {
			return nil, e
		}
		if n != 1 {
			r, e = q.exec("update incident_snapshots set finished_at=? where id=? and status='INTERRUPTED' and finished_at is null", at, c.ID)
			if e != nil {
				return nil, e
			}
			if n, e = r.RowsAffected(); e != nil || n != 1 {
				return nil, reject(409, "快照采集已结束")
			}
			status = "INTERRUPTED"
			s = nil
		}
		return object{"id": c.ID, "serverName": c.Name, "startedAt": c.Started, "finishedAt": at, "status": status, "data": s}, nil
	})
}

type snapshotBuffer struct{ buf bytes.Buffer }

func (b *snapshotBuffer) Write(p []byte) (int, error) {
	if len(p) > 256<<10-b.buf.Len() {
		return 0, errors.New("snapshot exceeds output budget")
	}
	return b.buf.Write(p)
}

func (q *request) readIncident(ctx context.Context, t sshTarget) *hostsnapshot.Sample {
	if t.ID == "" || q.api.Vault == nil {
		return nil
	}
	addr := net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
	release, e := q.api.Connections.Acquire(ctx, addr, false)
	if e != nil {
		return nil
	}
	defer release()
	b, e := q.checkBinding(t.CredentialID, "server", t.ID)
	if e != nil || field(b.row, "nonce") != t.Nonce {
		return nil
	}
	creds, e := q.api.Vault.Open(secrets.Envelope{Nonce: t.Nonce, Ciphertext: field(b.row, "ciphertext"), Tag: field(b.row, "auth_tag")})
	if e != nil {
		return nil
	}
	client, _, e := transport.Dial(ctx, transport.Endpoint{Address: addr, User: t.Username, Fingerprint: t.Fingerprint}, creds)
	if e != nil {
		return nil
	}
	defer client.Close()
	session, e := client.NewSession()
	if e != nil {
		return nil
	}
	defer session.Close()
	var output snapshotBuffer
	session.Stdin = strings.NewReader(hostsnapshot.Probe)
	session.Stdout = &output
	session.Stderr = io.Discard
	if e = session.Run(snapshotCommand); e != nil {
		return nil
	}
	s, e := hostsnapshot.Parse(output.buf.Bytes())
	if e != nil {
		return nil
	}
	docker, e := dockerendpoint.Open(t.Socket, client.DialContext)
	if e != nil {
		s.Note("DOCKER_PARTIAL")
		return s
	}
	defer docker.Close()
	dockerCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	reader := engine.Reader{Client: docker}
	rows, e := reader.ListContainers(dockerCtx, false)
	if e != nil {
		s.Note("DOCKER_PARTIAL")
	} else {
		s.Containers(rows)
	}
	return s
}
