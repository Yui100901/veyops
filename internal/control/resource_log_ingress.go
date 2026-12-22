package control

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/logextract"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
)

var regexpBasic = regexp.MustCompile(`(?i)basic\s+[^\s,]+`)
var logAuthValue = regexp.MustCompile(`(?i)(?:bearer|basic)\s+[^\s,]+|vn[rc]_[a-f0-9]{64}|(?:password|passwd|secret|api[_-]?key|token|private[_-]?key|authorization|cookie)["']?\s*[:=]\s*(?:"(?:\\.|[^"\\])*"|'[^']*'|[^\s,;]+)`)

func safeLogText(text, key string) (string, string) {
	// Remove known values and complete bearer tokens before recognizing
	// assignments, so "authorization: Bearer ..." never leaves a token tail.
	text = nodeSecret.ReplaceAllString(text, "[REDACTED]")
	text = regexpBasic.ReplaceAllString(text, "[REDACTED]")
	text = logAuthValue.ReplaceAllString(text, "[REDACTED]")
	text = redactLogText(text, secrets.RedactionPatterns(map[string]string{"key": key}))
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\t' {
			return ' '
		}
		return r
	}, text)
	if len(text) <= logextract.MaxBytes {
		return text, ""
	}
	end := logextract.MaxBytes - 3
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "…", "TOO_LONG"
}

type resourceLog struct {
	id, kind, source, message, location, protocol, level, text, digest, diagnostic string
	cap                                                                            nodeCapabilityRef
	observed, received                                                             int64
	live                                                                           bool
}

func validLogLevel(level string) bool {
	return slices.Contains([]string{"TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"}, level)
}

// Keep a reference to the original redacted service entry instead of a
// second copy. Its existing retention and collection cursor remain authoritative.
func (q *request) attachServiceLog(s logSource, key string, line sourceLine, clean string) error {
	if !q.api.Plan.Has("logs") || !q.api.Plan.Has("monitor") {
		return nil
	}
	level := "INFO"
	if line.Stream == "stderr" {
		level = "ERROR"
	}
	at := now()
	d := ""
	if len(clean) > logextract.MaxBytes || len(line.Text) > logextract.MaxBytes {
		d = "TOO_LONG"
	}
	v := resourceLog{id: key, kind: "MONITOR", source: s.Monitor, message: key, location: s.ID, protocol: s.Kind, level: level, observed: line.At, received: at, live: recentEvent(line.At, at), diagnostic: d, digest: tokenHash(clean)}
	return q.appendResourceLog(v)
}
func (q *request) appendResourceLog(v resourceLog) error {
	var next int64
	if e := q.row(`insert into resource_log_offsets(source_kind,source_id,last_position) values(?,?,1)
 on conflict(source_kind,source_id) do update set last_position=resource_log_offsets.last_position+1 returning last_position`, v.kind, v.source).Scan(&next); e != nil {
		return e
	}
	var original any
	if v.kind == "MONITOR" {
		original = v.id
	}
	if _, e := q.exec(`insert into resource_log_entries(id,source_kind,source_id,ordinal,message_id,capability_id,capability_version,service_entry_id,location_id,protocol,level,observed_at,received_at,live,message,digest,diagnostic)
 values(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, v.id, v.kind, v.source, next, v.message, v.cap.ID, v.cap.Version, original, v.location, v.protocol, v.level, v.observed, v.received, nodeBit(v.live), v.text, v.digest, v.diagnostic); e != nil {
		return e
	}
	if next > maxEntriesPerLogSource {
		if _, e := q.exec("delete from resource_log_entries where source_kind=? and source_id=? and ordinal<=?", v.kind, v.source, next-maxEntriesPerLogSource); e != nil {
			return e
		}
	}
	_, e := q.exec(`insert into resource_log_matches(log_id,rule_id,rule_version,live,status,created_at)
 select ?,id,version,?,'PENDING',? from resource_log_rules where source_kind=? and source_id=? and enabled=1 and capability_id=? and capability_version=?`,
		v.id, nodeBit(v.live), v.received, v.kind, v.source, v.cap.ID, v.cap.Version)
	return e
}
func (q *request) deviceLog(m deviceMessage, o object, key string) (object, error) {
	raw, level := field(o, "message"), field(o, "level")
	if !validLogLevel(level) || strings.TrimSpace(raw) == "" || m.Observed < m.Received-logRetentionDays*86400000 || strings.ContainsAny(raw, "\n\r") || key != "" && strings.Contains(m.Message, key) {
		return nil, reject(400, "日志需包含合法级别、七天内采集时间及一行正文")
	}
	text, diagnostic := safeLogText(raw, key)
	if len(raw) > logextract.MaxBytes {
		diagnostic = "TOO_LONG"
	}
	digest := tokenHash(encode([]any{m.Ref, m.Observed, m.Source.Historical, level, raw}))
	v := resourceLog{id: uuid.NewString(), kind: "NODE", source: m.Node, message: m.Message, cap: m.Ref, protocol: m.Source.Protocol, level: level,
		observed: m.Observed, received: m.Received, live: !m.Source.Historical && !m.Source.Retained && recentEvent(m.Observed, m.Received), text: text, digest: digest, diagnostic: diagnostic}
	// Serialize duplicate keys even when routes or capability versions differ.
	if err := q.lock("go:node-log/" + m.Node); err != nil {
		return nil, err
	}
	rows, err := q.rows("select digest,origin_json from node_message_records where node_id=? and kind='LOG' and message_id=?", m.Node, m.Message)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 {
		if rows[0]["digest"] != digest {
			return nil, reject(409, "相同的日志编号已用于不同内容")
		}
		var ack object
		err = json.Unmarshal([]byte(field(rows[0], "origin_json")), &ack)
		return ack, err
	}
	if e := q.appendResourceLog(v); e != nil {
		return nil, e
	}
	ack := object{"id": v.id, "messageId": v.message, "receivedAt": v.received, "diagnostic": v.diagnostic}
	m.Origin = encode(ack)
	if e := q.saveMessage(m, digest, "APPLIED"); e != nil {
		return nil, e
	}
	if v.live && q.api.Plan.Has("events") {
		var interval int64
		if e := q.row("select interval_seconds from node_bindings where node_id=? and capability_id=? and capability_version=?", m.Node, m.Ref.ID, m.Ref.Version).Scan(&interval); e != nil {
			return nil, e
		}
		if e := q.observePresence(m, interval); e != nil {
			return nil, e
		}
	}
	return ack, nil
}
