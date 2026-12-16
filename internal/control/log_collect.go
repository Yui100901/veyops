package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"golang.org/x/sync/errgroup"
	"net"
	"strconv"
	"strings"
	"time"
)

type logSource struct {
	ID, Host, Monitor, Project, Service, Kind, Selector, Runtime, Lease string
	From                                                                int64
	Target                                                              sshTarget
}

const maxEntriesPerLogSource = 5000

const sourceSelect = `select l.*,case when l.project_id is null then m.runtime_name else s.runtime_name end as runtime from service_log_sources l join service_monitors m on m.id=l.monitor_id join servers h on h.id=l.server_id left join services s on s.id=m.service_id left join projects p on p.id=m.project_id where l.enabled=1 and l.removed_at is null and h.is_active=1 and s.archived_at is null and p.deleted_at is null`

func sourceFrom(r object) logSource {
	return logSource{ID: field(r, "id"), Host: field(r, "server_id"), Monitor: field(r, "monitor_id"), Project: field(r, "project_id"), Service: field(r, "service_id"), Kind: field(r, "type"), Selector: field(r, "selector_json"), Runtime: field(r, "runtime"), From: r["read_from"].(int64), Lease: field(r, "lease")}
}
func (q *request) claimLogSources(at int64) ([]logSource, error) {
	var batch []logSource
	_, e := q.jobTransaction(func() (any, error) {
		if e := q.lock("go:service-log-claims"); e != nil {
			return nil, e
		}
		var busy int
		if e := q.row("select count(*) from service_log_sources where lease_until>?", at).Scan(&busy); e != nil || busy >= 2 {
			return nil, e
		}
		rows, e := q.rows("with due as ("+sourceSelect+" and l.next_at<=? and l.lease_until<=? and not exists(select 1 from service_log_sources x where x.server_id=l.server_id and x.lease_until>?)), ranked as (select due.*,row_number() over(partition by server_id order by next_at,id) as pos from due) select * from ranked where pos=1 order by next_at,id limit ?", at, at, at, 2-busy)
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			claim, err := q.leaseLogSource(r, at)
			if err != nil {
				return nil, err
			}
			if claim != nil {
				batch = append(batch, *claim)
			}
		}
		return nil, nil
	})
	return batch, e
}

// The caller holds the shared log claim lock and has checked host and global capacity.
func (q *request) leaseLogSource(r object, at int64) (*logSource, error) {
	s := sourceFrom(r)
	s.Lease = uuid.NewString()
	result, e := q.exec("update service_log_sources set lease=?,lease_until=?,attempted_at=? where id=? and lease_until<=? and enabled=1 and removed_at is null", s.Lease, at+60000, at, s.ID, at)
	if e != nil {
		return nil, e
	}
	n, e := result.RowsAffected()
	if e != nil {
		return nil, e
	}
	if n == 0 {
		return nil, nil
	}
	ts, e := q.sshTargets([]string{s.Host})
	if e == nil {
		s.Target = ts[0]
	} else {
		var p *problem
		if !errors.As(e, &p) {
			return nil, e
		}
	}
	return &s, nil
}
func (q *request) ownsLogSource(s logSource, at int64) (bool, error) {
	r, e := q.exec("update service_log_sources set lease=lease where id=? and lease=? and lease_until>? and removed_at is null and enabled=1", s.ID, s.Lease, at)
	if e != nil {
		return false, e
	}
	n, e := r.RowsAffected()
	if e != nil || n == 0 {
		return false, e
	}
	rows, e := q.rows(sourceSelect+" and l.id=?", s.ID)
	if e != nil || len(rows) != 1 {
		return false, e
	}
	latest := sourceFrom(rows[0])
	latest.Target = s.Target
	if latest != s {
		return false, nil
	}
	if s.Target.ID != "" {
		ts, e := q.sshTargets([]string{s.Host})
		if e != nil {
			var p *problem
			if errors.As(e, &p) {
				return false, nil
			}
			return false, e
		}
		if len(ts) != 1 || dockerEndpoint(ts[0]) != dockerEndpoint(s.Target) {
			return false, nil
		}
	}
	return true, nil
}
func (q *request) collectLogSource(ctx context.Context, s logSource) (bool, string) {
	if s.Target.ID == "" {
		return false, "主机凭据或 SSH 指纹不可用"
	}
	t := s.Target
	release, e := q.api.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if e != nil {
		return false, "采集已中断或超时"
	}
	defer release()
	secrets, e := q.logSecretValues(s)
	if e != nil {
		return false, "无法核验日志脱敏凭据"
	}
	var more bool
	var notice string
	e = q.withDockerSSH(ctx, t, func(ssh *transport.SSHClient) error {
		sel, e := parseObject(s.Selector)
		if e != nil {
			return e
		}
		var engine *client.Client
		type instance struct{ ID, Name string }
		var instances []instance
		switch s.Kind {
		case "SYSTEMD":
			unit := field(sel, "unit")
			switch field(sel, "kind") {
			case "RUNTIME_NAME":
				if s.Runtime == "" {
					return logProblem("缺少服务运行标识")
				}
				unit = s.Runtime + ".service"
			case "SYSTEMD_UNIT":
			default:
				return logProblem("单元选择无效")
			}
			instances = []instance{{unit, unit}}
		case "DOCKER":
			engine, e = dockerendpoint.Open(t.Socket, ssh.DialContext)
			if e != nil {
				return e
			}
			defer engine.Close()
			list, e := engine.ContainerList(ctx, client.ContainerListOptions{All: true})
			if e != nil {
				return e
			}
			for _, c := range list.Items {
				if len(c.Names) == 0 {
					continue
				}
				name := strings.TrimPrefix(c.Names[0], "/")
				match := false
				switch field(sel, "kind") {
				case "RUNTIME_NAME":
					actual := c.Labels["io.veyops.service"]
					if actual == "" {
						actual = name
					}
					match = !recreationCopy(name) && s.Runtime != "" && actual == s.Runtime
				case "CONTAINER_NAME":
					match = field(sel, "name") != "" && name == field(sel, "name")
				case "COMPOSE_SERVICE":
					match = field(sel, "project") != "" && field(sel, "service") != "" && c.Labels["com.docker.compose.project"] == field(sel, "project") && c.Labels["com.docker.compose.service"] == field(sel, "service")
				}
				if match {
					instances = append(instances, instance{c.ID, name})
				}
			}
			if len(instances) == 0 || len(instances) > 16 {
				return logProblem("日志源需匹配 1 至 16 个容器")
			}
		default:
			return logProblem("不支持的日志源")
		}
		for _, v := range instances {
			page, e := q.readLogPage(ctx, s, ssh, engine, v.ID)
			if e != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				notice = safeLogError(e)
				continue
			}
			valid, e := q.storeLogPage(s, v.ID, v.Name, page, secrets)
			if e != nil {
				return e
			}
			if !valid {
				return logProblem("日志源在采集期间变化")
			}
			more = more || page.More
			if page.Notice != "" {
				notice = page.Notice
			}
		}
		return nil
	})
	if e != nil {
		notice = safeLogError(e)
	}
	return more, notice
}
func safeLogError(e error) string {
	var p logProblem
	if errors.As(e, &p) {
		return string(p)
	}
	if errors.Is(e, context.DeadlineExceeded) || errors.Is(e, context.Canceled) {
		return "采集已中断或超时"
	}
	return "实例日志采集失败，请核对 SSH、权限与日志格式"
}
func (q *request) readLogPage(ctx context.Context, s logSource, ssh *transport.SSHClient, c *client.Client, id string) (sourcePage, error) {
	var prior logPosition
	rows, e := q.rows("select cursor from service_log_streams where source_id=? and instance_id=?", s.ID, id)
	if e != nil {
		return sourcePage{}, e
	}
	if len(rows) > 0 {
		if e = json.Unmarshal([]byte(field(rows[0], "cursor")), &prior); e != nil {
			return sourcePage{}, e
		}
	}
	start := max(s.From, now()-7*86400000)
	if c == nil {
		return journalPage(ssh, id, prior, start)
	}
	since := time.UnixMilli(start).UTC().Format(time.RFC3339Nano)
	ts, e := time.Parse(time.RFC3339Nano, prior.Stamp)
	if e == nil && ts.UnixMilli() >= start && prior.Count >= 0 {
		since = prior.Stamp
	} else {
		prior = logPosition{}
	}
	im, e := c.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if e != nil {
		return sourcePage{}, e
	}
	v := im.Container
	if v.ID != id || v.Config == nil || v.HostConfig == nil || v.HostConfig.LogConfig.Type == "none" {
		return sourcePage{}, logProblem("无法读取容器或日志驱动")
	}
	body, e := c.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Timestamps: true, Since: since})
	if e != nil {
		return sourcePage{}, e
	}
	defer body.Close()
	return dockerPage(body, v.Config.Tty, prior, start)
}
func (a *API) CollectDueServiceLogs(ctx context.Context, at int64) error {
	claims, e := a.recoveryRequest(ctx).claimLogSources(at)
	if e != nil {
		return e
	}
	var jobs errgroup.Group
	for _, s := range claims {
		jobs.Go(func() error {
			return a.collectClaimedLog(ctx, s)
		})
	}
	return jobs.Wait()
}
func (a *API) collectClaimedLog(ctx context.Context, s logSource) error {
	c, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	more, notice := a.recoveryRequest(c).collectLogSource(c, s)
	return a.recoveryRequest(ctx).finishLogSource(s, more, notice)
}
func (q *request) finishLogSource(s logSource, more bool, notice string) error {
	_, e := q.jobTransaction(func() (any, error) {
		at := now()
		ok, e := q.ownsLogSource(s, at)
		if e != nil || !ok {
			return nil, e
		}
		delay := int64(30000)
		if notice != "" {
			delay = 60000
		} else if more {
			delay = 1000
		}
		_, e = q.exec("update service_log_sources set lease=null,lease_until=0,error=nullif(?,''),next_at=?,succeeded_at=case when ?='' then ? else succeeded_at end where id=? and lease=?", notice, at+delay, notice, at, s.ID, s.Lease)
		if e != nil {
			return nil, e
		}
		_, e = q.exec("delete from service_log_entries where id in(select id from service_log_entries where source_id=? order by at desc,id desc limit 3000 offset ?)", s.ID, maxEntriesPerLogSource)
		return nil, e
	})
	return e
}
func (a *API) PruneServiceLogs(ctx context.Context, at int64) error {
	q := a.recoveryRequest(ctx)
	cut := at - 7*86400000
	for _, v := range []struct{ table, col string }{{"service_log_entries", "at"}, {"service_log_streams", "updated_at"}} {
		if _, e := q.exec(fmt.Sprintf("delete from %s where %s<?", v.table, v.col), cut); e != nil {
			return e
		}
	}
	return nil
}
