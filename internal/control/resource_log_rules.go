package control

import (
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/logextract"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type logRule struct {
	Name         string            `json:"name"`
	Capability   nodeCapabilityRef `json:"capability"`
	Level        string            `json:"level,omitempty"`
	Pattern      string            `json:"pattern"`
	Output       string            `json:"output"`
	Field        string            `json:"field,omitempty"`
	EventType    string            `json:"eventType,omitempty"`
	EventVersion int               `json:"typeVersion,omitempty"`
	Severity     string            `json:"severity,omitempty"`
}
type logProgram struct {
	rule    logRule
	matcher *logextract.Matcher
	field   *nodeField
}

func (q *request) compileLogRule(ref resourceRef, r logRule) (logProgram, error) {
	p := logProgram{rule: r}
	invalid := reject(400, "请检查规则名称、日志级别和输出声明")
	if !validText(r.Name, 1, 80) || r.Level != "" && !validLogLevel(r.Level) || sensitiveDeviceValues(object{"name": r.Name, "pattern": r.Pattern}, "") {
		return p, invalid
	}
	kind := ""
	if ref.Kind == "NODE" {
		list, e := q.effectiveNodeBindings([]string{ref.ID})
		if e != nil {
			return p, e
		}
		b, ok := findNodeBinding(list[ref.ID], r.Capability.ID, r.Capability.Version)
		if !ok || b.Direction != "REPORT" || !b.Enabled || b.State != "PUBLISHED" {
			return p, reject(409, "需选择当前节点启用的上报能力版本")
		}
		if r.Output == "PROPERTY" {
			if b.Policy.ReportMode != "DELTA" || !q.api.Plan.Has("telemetry") {
				return p, reject(400, "日志提取属性需要启用增量上报能力")
			}
			i := slices.IndexFunc(b.Fields, func(f nodeField) bool { return f.Key == r.Field })
			if i < 0 || secretMeta.MatchString(r.Field) || b.Fields[i].Type == "credential" {
				return p, reject(400, "只能提取已声明的非敏感属性")
			}
			p.field = &b.Fields[i]
			kind = p.field.Type
		}
	} else if ref.Kind != "MONITOR" || r.Capability != (nodeCapabilityRef{}) || r.Output != "EVENT" {
		return p, invalid
	}
	switch r.Output {
	case "PROPERTY":
		if r.EventType != "" || r.Severity != "" || r.EventVersion != 0 || r.Field == "" {
			return p, invalid
		}
	case "EVENT":
		if !q.api.Plan.Has("events") || r.Field != "" || !strings.HasPrefix(r.EventType, "log.") || !eventName.MatchString(r.EventType) || r.EventVersion < 1 || r.EventVersion > 1000000 || !eventLevel(r.Severity) {
			return p, reject(400, "事件规则需要 log. 开头的事件类型、版本和级别")
		}
	default:
		return p, invalid
	}
	var e error
	p.matcher, e = logextract.Compile(r.Pattern, kind)
	if e != nil {
		return p, reject(400, e.Error())
	}
	return p, nil
}
func (p logProgram) evaluate(message, level, diagnostic string) logextract.Result {
	if diagnostic == "TOO_LONG" {
		return logextract.Result{Status: "TOO_LONG", Reason: "日志已截断，不参与提取"}
	}
	if p.rule.Level != "" && p.rule.Level != level {
		return logextract.Result{Status: "UNMATCHED"}
	}
	r := p.matcher.Match(message, time.Now().Add(logextract.MatchBudget))
	if r.Status == "MATCHED" && p.field != nil && (!p.field.accepts(r.Value) || sensitiveDeviceValues(object{p.field.Key: r.Value}, "")) {
		return logextract.Result{Status: "INVALID", Reason: "捕获值不符合属性约束"}
	}
	return r
}

func (q *request) resourceLogRule() (any, error) {
	if q.Method != "GET" {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
	}
	ref, e := q.logRef()
	if e != nil {
		return nil, e
	}
	rule := chi.URLParam(q.Request, "rule")
	switch {
	case q.Method == "GET":
		rows, e := q.rows(`select id,version,name,spec_json,published_at as "publishedAt" from resource_log_rules where source_kind=? and source_id=? and enabled=1 order by published_at,id`, ref.Kind, ref.ID)
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			r["spec"], e = parseObject(r["spec_json"])
			if e != nil {
				return nil, e
			}
			delete(r, "spec_json")
		}
		return object{"items": rows}, nil
	case strings.HasSuffix(q.URL.Path, "/replay"):
		return q.replayLogs(ref, rule)
	case q.Method == "DELETE":
		if _, e = q.exec("update resource_log_rules set enabled=0 where id=? and source_kind=? and source_id=?", rule, ref.Kind, ref.ID); e != nil {
			return nil, e
		}
		return object{"id": rule, "enabled": false}, q.audit("LOG_RULE_DISABLE", ref.Kind, ref.ID, object{"rule": rule})
	}
	preview := strings.HasSuffix(q.URL.Path, "/preview")
	allowed := []string{"spec"}
	if preview {
		allowed = append(allowed, "sample", "sampleLevel")
	} else {
		allowed = append(allowed, "id", "expectedVersion")
	}
	body, e := q.nodeBody(allowed...)
	if e != nil {
		return nil, e
	}
	var r logRule
	if nodeDecode(body["spec"], &r) != nil {
		return nil, reject(400, "日志规则格式错误")
	}
	program, e := q.compileLogRule(ref, r)
	if e != nil {
		return nil, e
	}
	if preview {
		raw, level := field(body, "sample"), field(body, "sampleLevel")
		if len(raw) == 0 || len(raw) > 32768 || !validLogLevel(level) {
			return nil, reject(400, "请提供一条日志样例和级别")
		}
		text, d := safeLogText(raw, "")
		return object{"sample": text, "result": program.evaluate(text, level, d)}, nil
	}
	id, version := field(body, "id"), 1
	if id != "" {
		version = nodeInt(body["expectedVersion"]) + 1
		result, e := q.exec("update resource_log_rules set enabled=0 where id=? and version=? and source_kind=? and source_id=? and enabled=1", id, version-1, ref.Kind, ref.ID)
		if e != nil {
			return nil, e
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return nil, reject(409, "规则版本已变化")
		}
	} else {
		var n int
		if e = q.row("select count(*) from resource_log_rules where source_kind=? and source_id=? and enabled=1", ref.Kind, ref.ID).Scan(&n); e != nil {
			return nil, e
		}
		if n >= 8 {
			return nil, reject(409, "每个资源最多启用八条日志规则")
		}
		id = uuid.NewString()
	}
	_, e = q.exec(`insert into resource_log_rules(id,version,source_kind,source_id,capability_id,capability_version,name,spec_json,author_id,published_at,enabled) values(?,?,?,?,?,?,?,?,?,?,1)`, id, version, ref.Kind, ref.ID, r.Capability.ID, r.Capability.Version, r.Name, encode(r), q.user.ID, now())
	if e != nil {
		return nil, e
	}
	return object{"id": id, "version": version}, q.audit("LOG_RULE_PUBLISH", ref.Kind, ref.ID, object{"rule": id, "version": version})
}
func (q *request) replayLogs(ref resourceRef, id string) (any, error) {
	o, e := q.nodeBody("version", "logId", "limit")
	if e != nil {
		return nil, e
	}
	limit := nodeInt(o["limit"])
	if limit == 0 {
		limit = 100
	}
	if limit > 200 || limit < 1 || nodeInt(o["version"]) <= 0 {
		return nil, reject(400, "请指定规则版本和 1–200 条日志")
	}
	logID := field(o, "logId")
	result, e := q.exec(`insert into resource_log_matches(log_id,rule_id,rule_version,live,status,created_at)
 select l.id,r.id,r.version,0,'PENDING',? from resource_log_entries l join resource_log_rules r on l.source_kind=r.source_kind and l.source_id=r.source_id
 and l.capability_id=r.capability_id and l.capability_version=r.capability_version
 where r.id=? and r.version=? and r.enabled=1 and r.source_kind=? and r.source_id=? and (?='' or l.id=?)
 order by l.ordinal desc limit ? on conflict(log_id,rule_id,rule_version) do nothing`, now(), id, nodeInt(o["version"]), ref.Kind, ref.ID, logID, logID, limit)
	if e != nil {
		return nil, e
	}
	count, e := result.RowsAffected()
	if e != nil {
		return nil, e
	}
	return object{"queued": count, "live": false}, q.audit("LOG_REPLAY", ref.Kind, ref.ID, object{"rule": id, "version": o["version"], "count": count})
}
