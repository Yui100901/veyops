package control

import (
	"net/url"
	"strings"

	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/google/uuid"
)

func (q *request) signalVisible(project, run, recipient string) bool {
	actor, _, e := q.grantActor(project, recipient)
	if e != nil {
		return false
	}
	if !actor.Restricted {
		return true
	}
	reader := *q
	reader.user = actor
	access, e := reader.teamHistoryAccess()
	if e != nil {
		return false
	}
	predicate, args := reader.teamHistoryFilter(access, "")
	var allowed bool
	e = q.row("select exists(select 1 from execution_flow_runs r where r.id=? and r.project_id=? and r.deleted_at is null and "+predicate+")", append([]any{run, project}, args...)...).Scan(&allowed)
	return e == nil && allowed
}

func signalOutcome(r graphadvance.ResourceRequest, cycle, disposition string, delivered int) graphadvance.ResourceResult {
	messages := map[string]string{"DELIVERED": "站内通知已送达。", "DUPLICATE": "同一证据已经处理，未重复通知。", "MAINTENANCE": "当前节点处于维护窗口，通知已抑制。", "ONGOING": "同一告警尚未恢复，未重复通知。", "CLEAR": "当前没有待恢复的告警。", "OLDER": "已有更新的告警证据，忽略本次旧数据。", "NO_MATCH": "时间窗内没有匹配日志。"}
	cfg := obj(r.Definition["resourceSignal"])
	out := object{"disposition": disposition, "delivered": delivered, "queryId": cfg["queryId"], "ruleKey": cfg["ruleKey"]}
	if cycle != "" {
		out["alertId"] = cycle
	}
	return graphadvance.ResourceResult{Status: "SUCCESS", Message: messages[disposition], Output: out}
}

// The graph lock serializes two runs that observe the same sample. The
// receipt, open or recovered cycle, inbox rows and step output commit together.
func (q *request) deliverResourceSignal(r graphadvance.ResourceRequest, s querySource, recipients []string) (graphadvance.ResourceResult, error) {
	var empty graphadvance.ResourceResult
	for _, id := range recipients {
		if !q.signalVisible(r.Project, r.Run, id) {
			return resourceFailure("", "接收人无法查看本次运行。"), nil
		}
	}
	cfg := obj(r.Definition["resourceSignal"])
	rule, title, kind := field(cfg, "ruleKey"), strings.TrimSpace(field(cfg, "title")), field(r.Definition, "type")
	observed, _ := epochMillis(r.Evidence["observedAt"])
	if s.Kind == "QUERY_LOGS" && kind != "RESOLVE_ALERT" && r.Evidence["quality"] == "GOOD" && r.Evidence["count"] == float64(0) {
		return signalOutcome(r, "", "NO_MATCH", 0), nil
	}
	if kind == "RESOLVE_ALERT" && r.Evidence["quality"] != "GOOD" {
		return resourceFailure("", "缺测、过期或读取失败时不能确认恢复。"), nil
	}
	if observed == 0 || observed > r.At {
		observed = r.At
	}
	scope := tokenHash(encode([]any{r.Project, s.Node, s.Grant.Capability, s.Field, rule}))
	// The authenticated event ID, when present, identifies redeliveries even
	// when a later query would observe a different sample.
	evidence := []any{r.Evidence["sampleId"], r.Evidence["quality"]}
	if r.Evidence["sampleId"] == nil && kind != "NOTIFY" {
		// An empty window can close a later cycle as well as the first one.
		// Anchor missing data to the lifecycle, never the current wall clock.
		last, e := q.rows("select id,resolved_at from resource_alert_cycles where scope_hash=? order by opened_at desc,id desc limit 1", scope)
		if e != nil {
			return empty, e
		}
		if len(last) > 0 {
			evidence = append(evidence, last[0]["id"])
		}
	}
	if event := field(r.Trigger, "eventId"); event != "" {
		evidence = []any{event}
	}
	key := tokenHash(encode([]any{scope, kind, evidence}))
	rows, e := q.rows("select cycle_id from resource_signal_receipts where event_key=?", key)
	if e != nil {
		return empty, e
	}
	if len(rows) > 0 {
		return signalOutcome(r, field(rows[0], "cycle_id"), "DUPLICATE", 0), nil
	}
	cycle, disposition := "", "DELIVERED"
	if kind != "NOTIFY" {
		var latest int64
		if e = q.row("select coalesce(max(observed_at),0) from resource_signal_receipts where scope_hash=? and kind<>'NOTIFY'", scope).Scan(&latest); e != nil {
			return empty, e
		}
		active, e := q.rows("select id from resource_alert_cycles where scope_hash=? and resolved_at is null", scope)
		if e != nil {
			return empty, e
		}
		if len(active) > 0 {
			cycle = field(active[0], "id")
		}
		switch {
		case observed < latest:
			disposition = "OLDER"
		case kind == "OPEN_ALERT" && cycle != "":
			disposition = "ONGOING"
		case kind == "OPEN_ALERT":
			cycle = uuid.NewString()
			_, e = q.exec(`insert into resource_alert_cycles(id,project_id,scope_hash,source_kind,source_id,capability_id,capability_version,field_key,rule_key,title,opened_at,opened_run,opened_node)
 values(?,?,?,'NODE',?,?,?,?,?,?,?,?,?)`, cycle, r.Project, scope, s.Node, s.Grant.Capability.ID, s.Grant.Capability.Version, s.Field, rule, title, r.At, r.Run, r.Node)
		case kind == "RESOLVE_ALERT" && cycle == "":
			disposition = "CLEAR"
		case kind == "RESOLVE_ALERT":
			_, e = q.exec("update resource_alert_cycles set resolved_at=?,resolved_run=?,resolved_node=? where id=? and resolved_at is null", r.At, r.Run, r.Node, cycle)
		default:
			return resourceFailure("", "未注册的告警操作。"), nil
		}
		if e != nil {
			return empty, e
		}
	}
	if disposition == "DELIVERED" {
		var muted bool
		if e = q.row(`select exists(select 1 from maintenance_windows w where w.scope_type='NODE' and w.scope_id=?
 and w.starts_at<=? and w.ends_at>? and (w.ended_at is null or w.ended_at>?))`, s.Node, r.At, r.At, r.At).Scan(&muted); e != nil {
			return empty, e
		}
		if muted {
			disposition = "MAINTENANCE"
		}
	}
	delivered := 0
	if disposition == "DELIVERED" {
		level, label := "WARNING", "通知"
		if kind == "OPEN_ALERT" {
			level, label = "FAILURE", "告警"
		} else if kind == "RESOLVE_ALERT" {
			level, label = "NORMAL", "恢复"
		}
		href := "#/projects/" + url.PathEscape(r.Project) + "/execution-graph?pane=history&run=" + url.QueryEscape(r.Run) + "&node=" + url.QueryEscape(r.Node)
		for _, id := range recipients {
			if e = q.insertFlowNotice(id, "signal:"+key, r.Project, label+" · "+title, s.Grant.Name+" · "+rule, href, level, r.At, []flowNoticeMember{{r.Run, field(r.Definition, "name"), "SUCCESS"}}); e != nil {
				return empty, e
			}
			delivered++
		}
	}
	_, e = q.exec(`insert into resource_signal_receipts(event_key,scope_hash,cycle_id,project_id,kind,run_id,node_id,observed_at,created_at,disposition,delivered)
 values(?,?,?,?,?,?,?,?,?,?,?)`, key, scope, optionalString(cycle), r.Project, kind, r.Run, r.Node, observed, r.At, disposition, delivered)
	if e != nil {
		return empty, e
	}
	result := signalOutcome(r, cycle, disposition, delivered)
	return result, q.audit("flow.signal", "flow-run", r.Run, object{"nodeId": r.Node, "disposition": disposition, "alertId": cycle, "rule": rule, "count": delivered})
}

func (q *request) runAlert(run, id string) (object, error) {
	rows, e := q.rows(`select a.id,a.title,a.rule_key as "ruleKey",a.opened_at as "openedAt",a.resolved_at as "resolvedAt",
 a.opened_run as "openedRun",a.opened_node as "openedNode",a.resolved_run as "resolvedRun",a.resolved_node as "resolvedNode"
 from resource_alert_cycles a join execution_flow_runs r on r.project_id=a.project_id
 where r.id=? and a.id=?`, run, id)
	if e != nil || len(rows) == 0 {
		return nil, e
	}
	return rows[0], nil
}
