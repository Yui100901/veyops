package control

import (
	"encoding/json"
	"slices"
)

// Quality belongs to a field, not its containing packet. The header on
// node_report_latest is retained for clients displaying a snapshot time.
type propertySample struct {
	Message    string `json:"messageId"`
	Observed   int64  `json:"observedAt"`
	Received   int64  `json:"receivedAt"`
	Protocol   string `json:"protocol"`
	Quality    string `json:"quality"`
	Retained   bool   `json:"retained,omitempty"`
	Historical bool   `json:"historical,omitempty"`
	Operation  string `json:"operationId,omitempty"`
	Origin     string `json:"origin,omitempty"`
}

type reportAttributes struct {
	Operation  string            `json:"operationId,omitempty"`
	Clear      []string          `json:"clear,omitempty"`
	Quality    map[string]string `json:"quality,omitempty"`
	Historical bool              `json:"historical,omitempty"`
	Source     string            `json:"source,omitempty"`
}

func parseReportAttributes(o object, data object) (reportAttributes, error) {
	a := reportAttributes{Operation: field(o, "operationId")}
	bad := reject(400, "请核对属性值、质量、操作编号及清除字段")
	if _, ok := o["operationId"]; ok && (!nodeMessageID.MatchString(a.Operation) || nodeSecret.MatchString(a.Operation)) {
		return a, bad
	}
	if v, ok := o["clear"]; ok {
		if nodeDecode(v, &a.Clear) != nil || len(a.Clear) == 0 || len(a.Clear) > 64 || len(distinct(a.Clear)) != len(a.Clear) {
			return a, bad
		}
		slices.Sort(a.Clear)
		for _, k := range a.Clear {
			if data[k] != nil {
				return a, bad
			}
		}
	}
	if len(a.Clear) == 0 && len(data) == 0 {
		return a, bad
	}
	if v, ok := o["quality"]; ok {
		if nodeDecode(v, &a.Quality) != nil {
			return a, bad
		}
		for k, r := range a.Quality {
			if data[k] == nil || !slices.Contains([]string{"GOOD", "UNCERTAIN", "BAD"}, r) {
				return a, bad
			}
		}
	}
	if v, ok := o["historical"]; ok {
		h, valid := v.(bool)
		if !valid {
			return a, bad
		}
		a.Historical = h
	}
	return a, nil
}

func (a reportAttributes) validate(b nodeBinding, data object) error {
	fields := b.Fields
	if b.Policy.ReportMode == "DELTA" {
		fields = slices.Clone(fields)
		for i := range fields {
			fields[i].Required = false
		}
	} else if len(a.Clear) > 0 {
		return reject(400, "只有增量上报支持显式清除字段")
	}
	for _, k := range a.Clear {
		if !slices.ContainsFunc(fields, func(f nodeField) bool { return f.Key == k }) {
			return reject(400, "不能清除未声明的字段")
		}
	}
	_, e := nodeValues(fields, data, false)
	return e
}

// Decode the original v5 latest row lazily. No extra writes or synthetic
// real-time transitions are produced when older databases are opened.
func properties(raw string, fields []nodeField, data object, msg string, observed, received int64) (map[string]propertySample, error) {
	values := map[string]propertySample{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &values); err != nil {
			return nil, err
		}
	}
	if len(values) == 0 && observed > 0 {
		for _, f := range fields {
			quality := "GOOD"
			if _, ok := data[f.Key]; !ok {
				quality = "MISSING"
			}
			values[f.Key] = propertySample{Message: msg, Observed: observed, Received: received, Quality: quality, Protocol: "HTTPS"}
		}
	}
	return values, nil
}

func (q *request) advanceProperties(m deviceMessage, b nodeBinding, data object, a reportAttributes) error {
	// nodeRate serializes ingress for a bound capability. Lock the materialized
	// row as well, including for trusted internal sources such as log extraction.
	if _, err := q.exec(`insert into node_report_latest(node_id,capability_id,capability_version,message_id,observed_at,received_at,data_json)
 values(?,?,?,'',0,0,'{}') on conflict(node_id,capability_id,capability_version) do nothing`, m.Node, m.Ref.ID, m.Ref.Version); err != nil {
		return err
	}
	query := `select message_id,observed_at,received_at,data_json,properties_json from node_report_latest where node_id=? and capability_id=? and capability_version=?`
	if q.api.Database.Dialect == "postgres" {
		query += " for update"
	}
	var message, raw, meta string
	var observed, received int64
	if err := q.row(query, m.Node, m.Ref.ID, m.Ref.Version).Scan(&message, &observed, &received, &raw, &meta); err != nil {
		return err
	}
	var values object
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return err
	}
	info, e := properties(meta, b.Fields, values, message, observed, received)
	if e != nil {
		return e
	}
	advanced, live := []string{}, []string{}
	for _, f := range b.Fields {
		v, ok := data[f.Key]
		clear := slices.Contains(a.Clear, f.Key)
		if !ok && !clear && b.Policy.ReportMode == "DELTA" {
			continue
		}
		prev := info[f.Key]
		if m.Observed < prev.Observed || m.Observed == prev.Observed && m.Message <= prev.Message {
			continue
		}
		quality := a.Quality[f.Key]
		switch {
		case clear:
			quality = "CLEARED"
		case !ok:
			quality = "MISSING"
		case quality == "":
			quality = "GOOD"
		}
		advanced = append(advanced, f.Key)
		if ok {
			values[f.Key] = v
		} else {
			delete(values, f.Key)
		}
		sample := propertySample{Message: m.Message, Observed: m.Observed, Received: m.Received, Protocol: m.Source.Protocol, Quality: quality, Operation: m.Operation, Historical: m.Source.Historical, Retained: m.Source.Retained, Origin: a.Source}
		info[f.Key] = sample
		if quality == "GOOD" && !sample.Retained && !sample.Historical && m.Observed > prev.Observed && m.Observed <= m.Received && reportFreshness(m.Observed, f.period(int64(b.Interval)), m.Received) == "FRESH" {
			live = append(live, f.Key)
			if f.SetBy != nil {
				if err := q.verifyProperty(m, f.Key, v); err != nil {
					return err
				}
			}
		}
	}
	if len(live) > 0 && m.Source.Protocol != "LOG" {
		if err := q.observePresence(m, int64(b.Interval)); err != nil {
			return err
		}
	}
	if len(advanced) == 0 {
		return nil
	}
	if m.Observed > observed || m.Observed == observed && m.Message > message {
		message = m.Message
		observed = m.Observed
		received = m.Received
	}
	if _, e = q.exec(`update node_report_latest set message_id=?,observed_at=?,received_at=?,data_json=?,properties_json=?
 where node_id=? and capability_id=? and capability_version=?`, message, observed, received, encode(values), encode(info), m.Node, m.Ref.ID, m.Ref.Version); e != nil {
		return e
	}
	_, e = q.exec("update node_reports set advanced_json=?,live_json=? where node_id=? and message_id=?", encode(advanced), encode(live), m.Node, m.Message)
	if e != nil {
		return e
	}
	return q.evaluateProperties(m, b, data, info, advanced, live)
}

func propertyView(s propertySample, f nodeField, period, at int64) object {
	out := object{}
	if s.Observed > 0 {
		_ = json.Unmarshal([]byte(encode(s)), &out)
	} else {
		out["quality"] = "MISSING"
	}
	out["intervalSeconds"] = f.period(period)
	out["freshness"] = reportFreshness(s.Observed, f.period(period), at)
	return out
}

func (r channelRoute) inboundAttributes(o object) error {
	if v, ok := o["quality"]; ok {
		mapped, e := r.inbound(v)
		if e != nil {
			return e
		}
		o["quality"] = mapped
	}
	if v, ok := o["clear"]; ok {
		var fields []string
		if nodeDecode(v, &fields) != nil {
			return reject(400, "清除字段需为数组")
		}
		keys := map[string]string{}
		for k, ext := range r.Fields {
			keys[ext] = k
		}
		for i, k := range fields {
			if keys[k] == "" {
				return reject(400, "未绑定的清除字段")
			}
			fields[i] = keys[k]
		}
		o["clear"] = fields
	}
	return nil
}
