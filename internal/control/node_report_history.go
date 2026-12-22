package control

import (
	"encoding/base64"
	"encoding/json"
	"strconv"

	"github.com/go-chi/chi/v5"
)

type reportCursor struct {
	Scope    string
	Observed int64
	Message  string
}

func nodeReportHistory(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	var exists int
	if err := q.row("select count(*) from nodes where id=? and server_id is null", id).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, reject(404, "设备节点不存在")
	}
	p := q.URL.Query()
	limit, e := nodePageNumber(p.Get("limit"), 50, 200)
	if e != nil {
		return nil, e
	}
	capability := p.Get("capability")
	version, err := nodePageNumber(p.Get("version"), 0, 1000000)
	if err != nil || capability == "" && version != 0 || capability != "" && !validNodeKey(capability) {
		return nil, reject(400, "请检查能力和版本筛选条件")
	}
	where := "node_id=?"
	args := []any{id}
	if capability != "" {
		where += " and capability_id=?"
		args = append(args, capability)
		if version != 0 {
			where += " and capability_version=?"
			args = append(args, version)
		}
	}
	start, end := int64(0), int64(1<<53-1)
	for name, dest := range map[string]*int64{"from": &start, "to": &end} {
		if value := p.Get(name); value != "" {
			*dest, err = strconv.ParseInt(value, 10, 64)
			if err != nil || *dest < 0 || *dest > 1<<53-1 {
				return nil, reject(400, "时间筛选需使用毫秒时间戳")
			}
		}
	}
	if end < start {
		return nil, reject(400, "结束时间早于开始时间")
	}
	where += " and observed_at>=? and observed_at<=?"
	args = append(args, start, end)
	scope := tokenHash(encode(args))
	if value := p.Get("cursor"); value != "" {
		var cursor reportCursor
		raw, err := base64.RawURLEncoding.DecodeString(value)
		if err != nil || len(raw) > 512 || json.Unmarshal(raw, &cursor) != nil || cursor.Scope != scope || !nodeMessageID.MatchString(cursor.Message) || cursor.Observed < start || cursor.Observed > end {
			return nil, reject(400, "游标无效，请从头查询")
		}
		where += " and (observed_at<? or (observed_at=? and message_id<?))"
		args = append(args, cursor.Observed, cursor.Observed, cursor.Message)
	}
	history, e := q.rows(`select message_id as "messageId",capability_id as "id",capability_version as version,observed_at as "observedAt",received_at as "receivedAt",data_json,attributes_json,advanced_json,live_json,
 (select m.protocol from node_message_records m where m.node_id=n.node_id and m.message_id=n.message_id and m.kind='REPORT') as protocol,
 (select m.historical from node_message_records m where m.node_id=n.node_id and m.message_id=n.message_id and m.kind='REPORT') as historical,
 (select m.retained from node_message_records m where m.node_id=n.node_id and m.message_id=n.message_id and m.kind='REPORT') as retained
 from node_reports n where `+where+" order by observed_at desc,message_id desc limit ?", append(args, limit+1)...)
	if e != nil {
		return nil, e
	}
	out := object{"retentionDays": reportRetention / 86400000}
	if len(history) > limit {
		history = history[:limit]
		last := history[limit-1]
		out["nextCursor"] = base64.RawURLEncoding.EncodeToString([]byte(encode(reportCursor{scope, last["observedAt"].(int64), field(last, "messageId")})))
	}
	for _, h := range history {
		if h["protocol"] == nil {
			h["protocol"] = "HTTPS"
		}
		h["historical"] = h["historical"] == int64(1)
		h["retained"] = h["retained"] == int64(1)
		h["data"], err = parseObject(h["data_json"])
		if err != nil {
			return nil, err
		}
		delete(h, "data_json")
		for col, key := range map[string]string{"attributes_json": "attributes", "advanced_json": "advanced", "live_json": "live"} {
			var v any
			if err = json.Unmarshal([]byte(field(h, col)), &v); err != nil {
				return nil, err
			}
			h[key] = v
			delete(h, col)
		}
	}
	series, e := q.reportSeries(id)
	if e != nil {
		return nil, e
	}
	out["items"], out["series"] = history, series
	if q.api.Plan.Has("actions") {
		out["settings"], e = q.propertyChecks(id)
		if e != nil {
			return nil, e
		}
	}
	return out, nil
}

// Include earlier versions in history, with their own field definitions.
// An old Celsius reading can never appear under a newer Fahrenheit label.
func (q *request) reportSeries(id string) ([]object, error) {
	rows, e := q.rows(`select c.id,c.name,c.version,c.fields_json,c.policy_json,l.message_id,l.properties_json,
 case when c.state='PUBLISHED' and b.enabled=1 then 1 else 0 end as current_binding,
 b.interval_seconds as "intervalSeconds", l.observed_at as "observedAt",l.received_at as "receivedAt",l.data_json
 from (select capability_id,capability_version from node_bindings where node_id=?
 union select capability_id,capability_version from node_report_latest where node_id=?) v
 join node_capabilities c on c.id=v.capability_id and c.version=v.capability_version and c.direction='REPORT'
 left join node_bindings b on b.node_id=? and b.capability_id=c.id and b.capability_version=c.version
 left join node_report_latest l on l.node_id=? and l.capability_id=c.id and l.capability_version=c.version
 order by current_binding desc,c.id,c.version desc`, id, id, id, id)
	if e != nil {
		return nil, e
	}
	at := now()
	for _, r := range rows {
		var fields []nodeField
		if e = json.Unmarshal([]byte(field(r, "fields_json")), &fields); e != nil {
			return nil, e
		}
		r["fields"] = fields
		r["current"] = r["current_binding"] == int64(1)
		observed, _ := r["observedAt"].(int64)
		interval, _ := r["intervalSeconds"].(int64)
		r["freshness"] = reportFreshness(observed, interval, at)
		if r["data_json"] != nil {
			r["data"], e = parseObject(r["data_json"])
			if e != nil {
				return nil, e
			}
		}
		received, _ := r["receivedAt"].(int64)
		props, err := properties(field(r, "properties_json"), fields, obj(r["data"]), field(r, "message_id"), observed, received)
		if err != nil {
			return nil, err
		}
		var p capabilityPolicy
		if err = json.Unmarshal([]byte(field(r, "policy_json")), &p); err != nil {
			return nil, err
		}
		if p.ReportMode == "" {
			p.ReportMode = "SNAPSHOT"
		}
		r["reportMode"] = p.ReportMode
		meta := object{}
		for _, f := range fields {
			meta[f.Key] = propertyView(props[f.Key], f, interval, at)
		}
		r["properties"] = meta
		delete(r, "policy_json")
		delete(r, "message_id")
		delete(r, "properties_json")
		delete(r, "data_json")
		delete(r, "fields_json")
		delete(r, "current_binding")
	}
	return rows, nil
}
