package control

import (
	"context"
	"strconv"
	"time"

	"github.com/Yui100901/veyops/internal/addressprobe"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
)

const diagnosticTTL int64 = 120000

func (q *request) diagnosticAddress(id string, lock bool) (object, error) {
	query := `select a.id,a.url,a.binding_json,a.binding_server_id,h.host,coalesce(b.revision,0) as revision,coalesce(b.enabled,0) as enabled,
		b.server_id as "serverId",observer.name as location,b.current_json as observation,coalesce(b.certificate_days,30) as days,
		coalesce(b.interval_seconds,300) as "intervalSeconds",coalesce(b.failure_threshold,3) as "failureThreshold"
		from service_addresses a join services s on s.id=a.service_id join projects p on p.id=s.project_id
		left join servers h on h.id=a.binding_server_id left join address_probes b on b.address_id=a.id left join servers observer on observer.id=b.server_id
		where a.id=? and p.id<>? and p.deleted_at is null and s.archived_at is null and s.slug<>'_veyops_artifacts'`
	if lock && q.api.Database.Dialect == "postgres" {
		query += " for update of a"
	}
	rows, e := q.rows(query, id, systemProject)
	if e != nil || len(rows) == 0 {
		return nil, e
	}
	return rows[0], nil
}
func (q *request) startDiagnostic() (any, error) {
	id, e := resourceParam(q, "id")
	if e != nil {
		return nil, e
	}
	b, e := q.body("manager", "serverIds", "url", "revision")
	if e != nil {
		return nil, e
	}
	manager, mok := b["manager"].(bool)
	ids, iok := b["serverIds"].([]any)
	endpoint := field(b, "url")
	if !mok || !iok || len(ids) > 16 || (!manager && len(ids) == 0) || len(endpoint) > 2048 || !inRange(b["revision"], 0, (1<<53)-1, true) {
		return nil, reject(400, "诊断位置或修订参数无效")
	}
	if _, ok := addressprobe.RemoteArgument(endpoint); !ok {
		return nil, reject(400, "该地址不符合探测策略")
	}
	hosts := []string{}
	seen := map[string]bool{}
	for _, v := range ids {
		host, ok := v.(string)
		if !ok || uuid.Validate(host) != nil || seen[host] {
			return nil, reject(400, "诊断位置无效或重复")
		}
		seen[host] = true
		hosts = append(hosts, host)
	}
	report := uuid.NewString()
	at := now()
	rev := int64(b["revision"].(float64))
	targets := []sshTarget{}
	_, e = q.write(operator, false, func(q *request) (any, error) {
		if _, e := q.exec("update address_probe_guard set id=1 where id=1"); e != nil {
			return nil, e
		}
		address, e := q.diagnosticAddress(id, true)
		if e != nil {
			return nil, e
		}
		if address == nil {
			return nil, reject(404, "服务地址不存在")
		}
		if probeURL(address) != endpoint || address["revision"] != rev {
			return nil, reject(409, "地址已更新，请刷新后重新诊断")
		}
		if _, e = q.exec("insert into address_probes(address_id,revision,enabled,interval_seconds,failure_threshold,certificate_days,next_at,lease_until) values(?,0,0,300,3,30,0,0) on conflict(address_id) do nothing", id); e != nil {
			return nil, e
		}
		targets, e = q.sshTargets(hosts)
		if e != nil {
			return nil, e
		}
		for _, t := range targets {
			ok, e := q.inspectionHostAllowed(t, true)
			if e != nil {
				return nil, e
			}
			if !ok {
				return nil, reject(400, "所选位置已停用或尚未授权")
			}
		}
		if manager {
			targets = append(targets, sshTarget{Name: "管理端"})
		}
		var active int
		if e = q.row("select count(distinct report_id) from address_diagnostic_rows where result_json is null and created_at>?", at-diagnosticTTL).Scan(&active); e != nil {
			return nil, e
		}
		if active >= 2 {
			return nil, reject(503, "正在进行其他诊断，请稍后再试")
		}
		if _, e = q.exec("delete from address_diagnostic_rows where created_at<?", at-30*86400000); e != nil {
			return nil, e
		}
		for _, t := range targets {
			if _, e = q.exec("insert into address_diagnostic_rows(report_id,address_id,created_at,url,revision,location,name) values(?,?,?,?,?,?,?)", report, id, at, endpoint, rev, diagnosticLocation(t), t.Name); e != nil {
				return nil, e
			}
		}
		return nil, nil
	})
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithDeadline(context.WithoutCancel(q.Context()), time.UnixMilli(at+diagnosticTTL))
	go func() {
		defer cancel()
		var work errgroup.Group
		work.SetLimit(4)
		for _, t := range targets {
			if ctx.Err() != nil {
				break
			}
			work.Go(func() error {
				child := request{Request: q.Request.Clone(ctx), api: q.api}
				return child.recordDiagnostic(report, addressClaim{id: id, url: endpoint, revision: rev, host: t.ID, target: t}, at)
			})
		}
		_ = work.Wait()
	}()
	return object{"reportId": report}, nil
}
func diagnosticLocation(t sshTarget) string {
	if t.ID == "" {
		return "manager"
	}
	return t.ID
}
func (q *request) recordDiagnostic(report string, c addressClaim, started int64) error {
	valid := func(lock bool) (bool, error) {
		r, e := q.diagnosticAddress(c.id, lock)
		return r != nil && probeURL(r) == c.url && r["revision"] == c.revision, e
	}
	result, e := q.readAddressAt(c, func() (bool, error) { return valid(false) })
	if e != nil {
		result = addressprobe.Result{Status: "UNKNOWN", Category: "LOCATION"}
	}
	_, e = q.jobTransaction(func() (any, error) {
		if _, e := q.exec("update address_probe_guard set id=1 where id=1"); e != nil {
			return nil, e
		}
		ok, e := valid(true)
		if e != nil {
			return nil, e
		}
		receipt := object{"discarded": true}
		if ok {
			if c.host != "" {
				authorized, e := q.inspectionHostAllowed(c.target, true)
				if e != nil {
					return nil, e
				}
				if !authorized {
					result = addressprobe.Result{Status: "UNKNOWN", Category: "LOCATION"}
				}
			}
			trace := result.Trace
			if trace.Addresses == nil {
				trace.Addresses = []string{}
			}
			if trace.Durations == nil {
				trace.Durations = map[string]int64{}
			}
			var latency any
			if result.Status != "UNKNOWN" {
				latency = result.Latency
			}
			receipt = object{"status": result.Status, "category": result.Category, "httpStatus": result.HTTP, "certExpiresAt": result.Expiry, "latencyMs": latency, "stage": trace.Stage, "addresses": trace.Addresses, "durations": trace.Durations, "connectedIp": trace.ConnectedIP}
		}
		at := now()
		if at >= started+diagnosticTTL {
			return nil, nil
		}
		_, e = q.exec("update address_diagnostic_rows set checked_at=?,result_json=? where report_id=? and address_id=? and revision=? and url=? and location=? and result_json is null", at, encode(receipt), report, c.id, c.revision, c.url, diagnosticLocation(c.target))
		return nil, e
	})
	return e
}
func (q *request) diagnosticHistory() (any, error) {
	id, e := resourceParam(q, "id")
	if e != nil {
		return nil, e
	}
	r, e := q.diagnosticAddress(id, false)
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, reject(404, "服务地址不存在")
	}
	page := 1
	if s := q.URL.Query().Get("page"); s != "" {
		page, e = strconv.Atoi(s)
		if e != nil || page < 1 || page > 1000000 {
			return nil, reject(400, "页码无效")
		}
	}
	rows, e := q.rows(`select report_id,created_at,url,revision,location,name,checked_at,result_json from address_diagnostic_rows where address_id=? and report_id in(select report_id from address_diagnostic_rows where address_id=? group by report_id order by max(created_at) desc,report_id desc limit 10 offset ?) order by created_at desc,report_id desc,name,location`, id, id, (page-1)*10)
	if e != nil {
		return nil, e
	}
	reports := []object{}
	var cur object
	for _, row := range rows {
		if cur == nil || cur["id"] != row["report_id"] {
			cur = object{"id": row["report_id"], "createdAt": row["created_at"], "url": row["url"], "revision": row["revision"], "locations": []object{}}
			reports = append(reports, cur)
		}
		var result any
		discarded := false
		if row["result_json"] != nil {
			v, e := parseObject(row["result_json"])
			if e != nil {
				return nil, e
			}
			discarded = v["discarded"] == true
			if !discarded {
				result = v
			}
		}
		cur["locations"] = append(cur["locations"].([]object), object{"id": row["location"], "name": row["name"], "checkedAt": row["checked_at"], "result": result, "discarded": discarded, "interrupted": row["result_json"] == nil && now()-row["created_at"].(int64) >= diagnosticTTL})
	}
	return reports, nil
}
