package control

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/Yui100901/veyops/internal/logextract"
)

// The log is already durable. At most one output may be produced by a
// particular rule version. There is no ingress from a derived result.
func (q *request) applyLogResult(r object, p logProgram, x logextract.Result, at int64) (string, error) {
	id := field(r, "log_id")
	rule, version := field(r, "rule_id"), r["rule_version"].(int64)
	key := "log." + tokenHash(encode([]any{id, rule, version}))
	observed := r["observed_at"].(int64)
	live := r["live"] == int64(1) && recentEvent(observed, at)
	ref := newResourceRef(field(r, "source_kind"), field(r, "source_id"))
	var project string
	if ref.Kind == "MONITOR" {
		if !q.api.Plan.Has("monitor") {
			return "", grantDenied()
		}
		if e := q.row(`select coalesce(m.project_id,'') from service_monitors m join service_log_sources l on l.monitor_id=m.id
   left join projects p on p.id=m.project_id left join services s on s.id=m.service_id
   where m.id=? and l.id=? and l.removed_at is null and s.archived_at is null and p.deleted_at is null and l.enabled=1`, ref.ID, r["location_id"]).Scan(&project); e != nil {
			return "", e
		}
	} else {
		var n int
		if e := q.row("select count(*) from nodes where id=? and state='ACTIVE'", ref.ID).Scan(&n); e != nil || n != 1 || !q.api.Plan.Has("nodes") {
			return "", grantDenied()
		}
	}
	switch p.rule.Output {
	case "PROPERTY":
		src := device.Source{Protocol: "LOG", Endpoint: rule, External: id, Revision: version, Historical: !live}
		_, e := q.persistReport(ref.ID, p.rule.Capability, key, object{p.rule.Field: x.Value}, object{"observedAt": float64(observed), "historical": !live}, src)
		return key, e
	case "EVENT":
		v := resourceEvent{Source: ref, Origin: "LOG", Key: key, Project: project, Level: p.rule.Severity, Data: object{}, Occurred: observed, Received: at, Live: live,
			Type: p.rule.EventType, Version: p.rule.EventVersion, Capability: p.rule.Capability, Cause: id, Depth: 1,
			Evidence: object{"logId": id, "ruleId": rule, "ruleVersion": version, "protocol": r["protocol"], "locationId": r["location_id"], "historical": !live}}
		_, err := q.publishResourceEvent(&v)
		return v.ID, err
	}
	return "", errors.New("unsupported output")
}
func (q *request) processLogMatches(at int64) error {
	statement := `select m.*,l.source_id,l.source_kind,l.location_id,l.protocol,l.observed_at,l.level,l.diagnostic,
 coalesce(s.message,l.message) as message,r.spec_json,r.enabled from resource_log_matches m
 join resource_log_entries l on l.id=m.log_id
 left join service_log_entries s on s.id=l.service_entry_id
 join resource_log_rules r on r.id=m.rule_id and r.version=m.rule_version
 where m.status='PENDING' order by m.created_at,l.source_kind,l.source_id,l.ordinal,m.rule_id limit 100`
	if q.api.Database.Dialect == "postgres" {
		statement += " for update of m skip locked"
	}
	rows, e := q.rows(statement)
	if e != nil {
		return e
	}
	programs := map[string]logProgram{}
	for _, r := range rows {
		id := field(r, "rule_id") + "/" + strconv.FormatInt(r["rule_version"].(int64), 10)
		ref := newResourceRef(field(r, "source_kind"), field(r, "source_id"))
		prog, ok := programs[id]
		if !ok && r["enabled"] == int64(1) && q.api.Plan.Has(ref.Module) {
			var spec logRule
			if json.Unmarshal([]byte(field(r, "spec_json")), &spec) == nil {
				prog, e = q.compileLogRule(ref, spec)
				if e == nil {
					programs[id] = prog
				} else {
					prog = logProgram{}
				}
			}
		}
		x := logextract.Result{Status: "DISABLED", Reason: "规则、模块或绑定已不可用"}
		result := ""
		if prog.matcher != nil {
			msg, _ := safeLogText(field(r, "message"), "")
			x = prog.evaluate(msg, field(r, "level"), field(r, "diagnostic"))
			if x.Status == "MATCHED" {
				if _, e = q.exec("savepoint emit_log_result"); e != nil {
					return e
				}
				result, e = q.applyLogResult(r, prog, x, at)
				if e != nil {
					if _, e = q.exec("rollback to savepoint emit_log_result"); e != nil {
						return e
					}
					result = ""
					x = logextract.Result{Status: "FAILED", Reason: "来源已失效或派生值写入失败"}
				} else {
					x.Status = "APPLIED"
				}
				if _, e = q.exec("release savepoint emit_log_result"); e != nil {
					return e
				}
			}
		}
		if _, e = q.exec(`update resource_log_matches set status=?,reason=?,result_id=?,processed_at=? where log_id=? and rule_id=? and rule_version=?`,
			x.Status, x.Reason, result, at, r["log_id"], r["rule_id"], r["rule_version"]); e != nil {
			return e
		}
	}
	return nil
}
func (a *API) ExtractLogs(owner failureOwner) func(context.Context, int64) error {
	return func(ctx context.Context, at int64) error {
		if !a.Plan.Has("logs") {
			return nil
		}
		q := a.recoveryRequest(ctx)
		_, e := q.jobTransaction(func() (any, error) {
			if err := owner(ctx, q.tx); err != nil {
				return nil, err
			}
			if _, err := q.exec(`delete from resource_log_entries where id in (select id from resource_log_entries where received_at<? order by received_at,id limit 2000)`, at-logRetentionDays*86400000); err != nil {
				return nil, err
			}
			if _, err := q.exec(`delete from node_message_records where (node_id,kind,message_id) in
    (select node_id,kind,message_id from node_message_records where kind='LOG' and received_at<? order by received_at,node_id,message_id limit 2000)`, at-logRetentionDays*86400000); err != nil {
				return nil, err
			}
			return nil, q.processLogMatches(at)
		})
		return e
	}
}
