package control

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/Yui100901/veyops/internal/deliveryexec"
	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/release"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
	"github.com/pkg/sftp"
)

type releaseChecks struct {
	slots   chan struct{}
	busy    sync.Map
	observe func(context.Context, *request, sshTarget, deliveryexec.VersionProof) deliveryexec.Reading
}

func newReleaseChecks() *releaseChecks {
	return &releaseChecks{slots: make(chan struct{}, 6), observe: readLiveVersion}
}

// Every remote read is outside the DB transaction. Recheck the session and
// pinned endpoint *after* admission, before decrypting the SSH credential.
func (q *request) inspectOverSSH(ctx context.Context, target sshTarget, fn func(*transport.SSHClient) error) error {
	done, err := q.api.Connections.Acquire(ctx, net.JoinHostPort(target.Host, strconv.Itoa(target.Port)), false)
	if err != nil {
		return err
	}
	defer done()
	live := *q
	live.Request = q.Request.WithContext(ctx)
	if err = live.authorize(operator, false); err != nil {
		return err
	}
	if live.user.ID != q.user.ID {
		return reject(403, "核对操作人已变化")
	}
	current, err := live.sshTargets([]string{target.ID})
	if err != nil {
		return err
	}
	if dockerEndpoint(current[0]) != dockerEndpoint(target) {
		return reject(409, "服务器身份已变化")
	}
	return live.withDockerSSH(ctx, target, fn)
}

func readLiveVersion(ctx context.Context, q *request, t sshTarget, v deliveryexec.VersionProof) deliveryexec.Reading {
	var result deliveryexec.Reading
	err := q.inspectOverSSH(ctx, t, func(ssh *transport.SSHClient) error {
		if v.FileID != "" {
			fs, err := sftp.NewClient(ssh.Client)
			if err != nil {
				return err
			}
			defer fs.Close()
			key, err := release.Observe(fs, v.Root, v.Owner)
			if err != nil {
				return err
			}
			result = v.CompareFile(key)
			return nil
		}
		engine, err := dockerendpoint.Open(t.Socket, ssh.DialContext)
		if err != nil {
			return err
		}
		defer engine.Close()
		evidence, err := deliveryexec.ReadRuntime(ctx, engine, v.Runtime)
		if err != nil {
			return err
		}
		result = v.CompareRuntime(evidence)
		return nil
	})
	if err != nil {
		return deliveryexec.Reading{Status: "UNKNOWN", Reason: "无法核对服务器身份、版本目录或运行实例"}
	}
	return result
}

func (checks *releaseChecks) read(q *request, h *versionHost, l checkLocation) deliveryexec.Reading {
	switch {
	case l.result["expectedRecordId"] == nil:
		return deliveryexec.Reading{Status: "NO_EXPECTED", Reason: "该位置没有已激活的发布版本"}
	case l.proof.Expected() == "":
		return deliveryexec.Reading{Status: "UNKNOWN", Reason: "发布记录缺少可核对的版本目录或不可变镜像证据"}
	case h.identity.ID == "":
		return deliveryexec.Reading{Status: "UNKNOWN", Reason: "服务器已停用或缺少有效的 SSH 凭据及主机指纹"}
	case l.proof.HostFingerprint != "" && l.proof.HostFingerprint != h.identity.Fingerprint:
		return deliveryexec.Reading{Status: "UNKNOWN", Reason: "单容器的发布宿主身份与登记证据不一致"}
	}
	ctx, cancel := context.WithTimeout(q.Context(), 18*time.Second)
	defer cancel()
	select {
	case checks.slots <- struct{}{}:
		defer func() { <-checks.slots }()
	case <-ctx.Done():
		return deliveryexec.Reading{Status: "UNKNOWN", Reason: "等待服务器核对超时"}
	}
	return checks.observe(ctx, q, h.identity, l.proof)
}

func (c *releaseChecks) collect(q *request, scope versionScope) error {
	hosts := make(chan *versionHost, len(scope.hosts))
	for _, h := range scope.hosts {
		hosts <- h
	}
	close(hosts)
	var wg sync.WaitGroup
	for range scope.limit {
		wg.Go(func() {
			for h := range hosts {
				for _, l := range h.locations {
					if q.Context().Err() != nil {
						return
					}
					r := c.read(q, h, l)
					l.result["status"], l.result["reason"], l.result["checkedAt"] = r.Status, r.Reason, now()
					if r.Actual != "" {
						l.result["actual"] = r.Actual
					}
					if r.Replicas != nil {
						l.result["replicas"] = r.Replicas
					}
				}
			}
		})
	}
	wg.Wait()
	return q.Context().Err()
}

func (c *releaseChecks) create(q *request) (any, error) {
	sel, err := q.versionSelection()
	if err != nil {
		return nil, err
	}
	key := [2]string{sel.service, sel.environment}
	if _, busy := c.busy.LoadOrStore(key, true); busy {
		return nil, reject(409, "该服务环境正在核对版本")
	}
	defer c.busy.Delete(key)
	started := now()
	var before versionScope
	_, err = readSnapshot(operator, func(q *request) (any, error) {
		var e error
		before, e = sel.read(q, false)
		return nil, e
	})(q)
	if err != nil {
		return nil, err
	}
	if err = c.collect(q, before); err != nil {
		return nil, err
	}
	actor := q.user.ID
	return q.write(operator, false, func(q *request) (any, error) {
		if q.user.ID != actor {
			return nil, reject(403, "核对操作人已变化")
		}
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		after, err := sel.read(q, true)
		if err != nil {
			var p *problem
			if errors.As(err, &p) && p.status == 400 {
				return nil, reject(409, "部署目标已变化，请重新核对")
			}
			return nil, err
		}
		return sel.persist(q, before, after, started)
	})
}

func hostVersionStatus(locations []object) string {
	matched, empty := true, true
	for _, loc := range locations {
		if loc["status"] == "DRIFT" {
			return "DRIFT"
		}
		matched = matched && loc["status"] == "MATCH"
		empty = empty && loc["status"] == "NO_EXPECTED"
	}
	if empty {
		return "NO_EXPECTED"
	}
	if matched {
		return "MATCH"
	}
	return "UNKNOWN"
}

func (v versionSelection) persist(q *request, before, after versionScope, started int64) (object, error) {
	current := map[string]*versionHost{}
	var ids []string
	for _, h := range after.hosts {
		current[h.id] = h
		ids = append(ids, h.id)
	}
	if len(current) != len(before.hosts) {
		return nil, reject(409, "部署目标已变化，请重新核对")
	}
	rows, err := q.rows("select server_id,scope_key,actual,checked_at from service_version_observations where service_id=? and environment_id=? and server_id in ("+q.listParam()+")", v.service, v.environment, encode(ids))
	if err != nil {
		return nil, err
	}
	prior := map[[2]string]object{}
	for _, row := range rows {
		prior[[2]string{field(row, "server_id"), field(row, "scope_key")}] = row
	}
	targets := make([]object, 0, len(ids))
	counts := map[string]int{"MATCH": 0, "DRIFT": 0, "UNKNOWN": 0, "NO_EXPECTED": 0}
	for _, h := range before.hosts {
		next := current[h.id]
		if next == nil {
			return nil, reject(409, "部署目标已变化，请重新核对")
		}
		revisions := map[string]string{}
		for _, l := range next.locations {
			revisions[l.scope] = l.revision
		}
		changed := dockerEndpoint(h.identity) != dockerEndpoint(next.identity) || len(h.locations) != len(revisions)
		for _, l := range h.locations {
			if _, exists := revisions[l.scope]; !exists {
				changed = true
			}
		}
		locations := make([]object, 0, len(h.locations))
		for _, l := range h.locations {
			loc := l.result
			if changed || revisions[l.scope] != l.revision {
				loc["status"], loc["reason"], loc["actual"] = "UNKNOWN", "核对期间部署记录或服务器连接身份已变化，请重新核对", nil
				delete(loc, "replicas")
			}
			if loc["status"] == "UNKNOWN" {
				prev := prior[[2]string{h.id, l.scope}]
				if prev != nil && prev["checked_at"].(int64) <= loc["checkedAt"].(int64) {
					loc["previous"] = object{"actual": prev["actual"], "checkedAt": prev["checked_at"]}
				}
			} else if (loc["status"] == "MATCH" || loc["status"] == "DRIFT") && field(loc, "actual") != "" {
				_, err = q.exec(`insert into service_version_observations(service_id,environment_id,server_id,scope_key,actual,checked_at) values(?,?,?,?,?,?)
     on conflict(service_id,environment_id,server_id,scope_key) do update set actual=excluded.actual,checked_at=excluded.checked_at
     where service_version_observations.checked_at<excluded.checked_at`, v.service, v.environment, h.id, l.scope, loc["actual"], loc["checkedAt"])
				if err != nil {
					return nil, err
				}
			}
			locations = append(locations, loc)
		}
		status := hostVersionStatus(locations)
		counts[status]++
		targets = append(targets, object{"serverId": h.id, "serverName": h.name, "status": status, "locations": locations})
	}
	id, finished := uuid.NewString(), now()
	_, err = q.exec("insert into service_version_reports(id,service_id,environment_id,created_at,finished_at,counts_json,targets_json) values(?,?,?,?,?,?,?)", id, v.service, v.environment, started, finished, encode(counts), encode(targets))
	if err != nil {
		return nil, err
	}
	err = q.audit("service.version.check", "service", v.service, object{"projectId": v.project, "environmentId": v.environment, "reportId": id, "counts": counts})
	return object{"id": id, "environmentId": v.environment, "createdAt": started, "finishedAt": finished, "counts": counts, "targets": targets}, err
}
