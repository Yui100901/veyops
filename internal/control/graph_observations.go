package control

import (
	"encoding/json"
	"errors"
	"math"
	"strings"

	"github.com/Yui100901/veyops/internal/flowsteps"
	"github.com/Yui100901/veyops/internal/graphadvance"
)

func (q *request) observeResource(r graphadvance.ResourceRequest) (graphadvance.ResourceResult, error) {
	deny := resourceFailure("", "查询范围、接收人权限或授权已变化，执行已停止。")
	if e := q.graphLock(); e != nil {
		return deny, e
	}
	actor, _, e := q.grantActor(r.Project, r.Actor)
	if e != nil {
		return deny, nil
	}
	q.user = actor
	if r.Trigger["kind"] == flowEventKind {
		var revision int64
		if nodeDecode(r.Trigger["revision"], &revision) != nil || !q.validEventStart(&flowActionOrigin{Run: r.Run, Rule: field(r.Trigger, "id"), RuleVersion: revision, Project: r.Project, Entry: r.Entry, Version: r.Version}) {
			return resourceFailure("", "事件授权、入口或时效已失效。"), nil
		}
	}
	query := r.Definition
	if r.Query != nil {
		query = r.Query
	}
	scene, e := q.restoreScene(r.Project, r.Pin)
	if e != nil {
		return deny, nil
	}
	query, e = scene.query(query, r.Actor)
	if e != nil {
		return deny, nil
	}
	s, e := q.observationSource(r.Project, query)
	if e != nil || tokenHash(encode(s.scope())) != r.Pin["digest"] {
		return deny, nil
	}
	if r.Query != nil {
		ids, e := q.signalRecipients(r.Project, s, obj(r.Definition["resourceSignal"]))
		if e != nil {
			return deny, nil
		}
		return q.deliverResourceSignal(r, s, ids)
	}

	// Isolate a read error from the transaction recording its FAILED-quality
	// result. Authorization errors above are never converted into data branches.
	if _, e = q.exec("savepoint resource_read"); e != nil {
		return deny, e
	}
	out, e := q.readObservation(s, r.At)
	if e != nil {
		if _, e = q.exec("rollback to savepoint resource_read"); e != nil {
			return deny, e
		}
		out = object{"quality": "FAILED", "freshness": "UNKNOWN", "reason": "读取失败"}
	}
	if _, e = q.exec("release savepoint resource_read"); e != nil {
		return deny, e
	}
	out["queryAt"], out["nodeId"], out["capability"], out["field"] = r.At, s.Node, s.Grant.Capability, s.Field
	if len(encode(out)) > 8192 {
		return resourceFailure("", "查询输出超过上限。"), nil
	}
	return graphadvance.ResourceResult{Status: "SUCCESS", Output: out, Message: "已核对授权来源和数据质量。"}, nil
}

func (q *request) readObservation(s querySource, at int64) (object, error) {
	if s.Kind == "QUERY_LOGS" {
		return q.readSignalLogs(s, at)
	}
	var period int64
	cap := s.Grant.Capability
	e := q.row("select interval_seconds from node_bindings where node_id=? and capability_id=? and capability_version=? and enabled=1", s.Node, cap.ID, cap.Version).Scan(&period)
	if e != nil {
		return nil, e
	}
	period = s.FieldDef.period(period)
	if s.Kind == "QUERY_METRIC" {
		return q.readSignalMetric(s, period, at)
	}
	rows, e := q.rows("select data_json,properties_json,message_id,observed_at,received_at from node_report_latest where node_id=? and capability_id=? and capability_version=?", s.Node, cap.ID, cap.Version)
	if e != nil {
		return nil, e
	}
	typ := resourceFieldKind([]nodeField{s.FieldDef}, s.Field)
	out := object{"type": typ, "unit": s.FieldDef.Unit, "quality": "MISSING", "freshness": "NEVER", "count": 0}
	if len(rows) == 0 {
		return out, nil
	}
	row := rows[0]
	data, e := parseObject(row["data_json"])
	if e != nil {
		return nil, e
	}
	props, e := properties(field(row, "properties_json"), []nodeField{s.FieldDef}, data, field(row, "message_id"), row["observed_at"].(int64), row["received_at"].(int64))
	if e != nil {
		return nil, e
	}
	p := props[s.Field]
	if p.Observed == 0 {
		return out, nil
	}
	out["observedAt"], out["receivedAt"], out["sampleId"] = p.Observed, p.Received, tokenHash(p.Message)
	freshness := reportFreshness(p.Observed, period, at)
	if s.Age > 0 && at-p.Observed > int64(s.Age)*1000 {
		freshness = "STALE"
	}
	out["freshness"] = freshness
	v := data[s.Field]
	switch {
	case p.Quality == "MISSING" || p.Quality == "CLEARED":
	case p.Quality != "GOOD" || p.Observed > at || p.Retained || p.Historical || !flowsteps.Scalar(typ, v) || flowsteps.Sensitive(v) || sensitiveDeviceValues(object{s.Field: v}, ""):
		out["quality"], out["reason"] = "FAILED", "数据质量异常或非实时采样"
	case freshness == "STALE":
		out["quality"] = "STALE"
	default:
		out["quality"], out["count"], out[strings.ToLower(typ)] = "GOOD", 1, v
	}
	return out, nil
}

func (q *request) readSignalMetric(s querySource, period, at int64) (object, error) {
	from := at - int64(s.Window)*1000
	ref := s.Grant.Capability
	live := "exists(select 1 from json_each(live_json) where value=?)"
	if q.api.Database.Dialect == "postgres" {
		live = "exists(select 1 from jsonb_array_elements_text(live_json::jsonb) where value=?)"
	}
	rows, e := q.rows(`select data_json,observed_at,received_at,message_id from node_reports where node_id=? and capability_id=? and capability_version=?
 and observed_at between ? and ? and received_at<=? and `+live+" order by observed_at desc,message_id desc limit ?", s.Node, ref.ID, ref.Version, from, at, at, s.Field, s.Limit)
	if e != nil {
		return nil, e
	}
	out := object{"type": "NUMBER", "unit": s.FieldDef.Unit, "quality": "MISSING", "freshness": "NEVER", "count": len(rows), "from": from, "limit": s.Limit, "aggregate": s.Aggregate}
	if len(rows) == 0 {
		return out, nil
	}
	var value float64
	for i, row := range rows {
		var data object
		if json.Unmarshal([]byte(field(row, "data_json")), &data) != nil {
			return nil, errors.New("invalid sample")
		}
		v, ok := data[s.Field].(float64)
		if !ok {
			return nil, errors.New("invalid metric field")
		}
		switch s.Aggregate {
		case "AVG":
			value += v / float64(len(rows))
		case "MIN":
			if i == 0 || value > v {
				value = v
			}
		case "MAX":
			if i == 0 || value < v {
				value = v
			}
		case "LAST":
			if i == 0 {
				value = v
			}
		}
	}
	if math.IsInf(value, 0) || math.IsNaN(value) {
		return nil, errors.New("invalid aggregate")
	}
	newest := rows[0]
	observed := newest["observed_at"].(int64)
	out["observedAt"], out["receivedAt"], out["sampleId"] = observed, newest["received_at"], tokenHash(field(newest, "message_id"))
	out["freshness"] = reportFreshness(observed, period, at)
	if out["freshness"] == "STALE" {
		out["quality"] = "STALE"
	} else {
		out["number"], out["quality"] = value, "GOOD"
	}
	return out, nil
}

// Only matching counts, timestamps, levels and opaque row IDs can enter a
// graph. The message body stays in the protected, redacted log reader.
func (q *request) readSignalLogs(s querySource, at int64) (object, error) {
	from := at - int64(s.Window)*1000
	where := "source_kind='NODE' and source_id=? and capability_id=? and capability_version=? and observed_at between ? and ? and received_at<=? and live=1 and diagnostic=''"
	ref := s.Grant.Capability
	args := []any{s.Node, ref.ID, ref.Version, from, at, at}
	if s.Level != "" {
		where += " and level=?"
		args = append(args, s.Level)
	}
	if s.Contains != "" {
		if q.api.Database.Dialect == "postgres" {
			where += " and strpos(message,?)>0"
		} else {
			where += " and instr(message,?)>0"
		}
		args = append(args, s.Contains)
	}
	rows, e := q.rows(`select id,observed_at as "observedAt",received_at as "receivedAt",level from resource_log_entries where `+where+" order by observed_at desc,ordinal desc limit ?", append(args, s.Limit)...)
	if e != nil {
		return nil, e
	}
	out := object{"type": "NUMBER", "unit": "条", "quality": "GOOD", "freshness": "FRESH", "count": len(rows), "number": len(rows), "limit": s.Limit, "from": from, "matches": rows[:min(len(rows), 8)]}
	if len(rows) > 0 {
		out["observedAt"], out["receivedAt"], out["sampleId"] = rows[0]["observedAt"], rows[0]["receivedAt"], rows[0]["id"]
	}
	return out, nil
}
