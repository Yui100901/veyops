package control

import (
	"github.com/go-chi/chi/v5"
	"slices"
)

// Read the compact host state without transferring the raw counter baseline.
const latestHost = `select s.id,coalesce(h.enabled,1) as enabled,h.interface_name,h.attempt_at,h.sampled_at,h.error,h.metrics_json,case when h.raw_json is null then 0 else 1 end as baseline from servers s left join monitor_hosts h on h.server_id=s.id where s.is_active=1`

func (q *request) monitorSettings() (object, error) {
	var enabled, interval, retention, concurrency int64
	if e := q.row("select enabled,interval_seconds,retention_days,concurrency from monitor_settings where id=1").Scan(&enabled, &interval, &retention, &concurrency); e != nil {
		return nil, e
	}
	return object{"enabled": enabled != 0, "intervalSeconds": interval, "retentionDays": retention, "concurrency": concurrency}, nil
}
func preferredInterface(metrics object, selected string) string {
	if selected != "" {
		return selected
	}
	first := ""
	for _, v := range items(metrics["network"]) {
		nic := field(obj(v), "name")
		if first == "" {
			first = nic
		}
		if nic != "lo" {
			return nic
		}
	}
	return first
}
func latestHostView(row, settings object, at int64, summary bool) (object, error) {
	sampled, _ := row["sampled_at"].(int64)
	if sampled < at-86400000*settings["retentionDays"].(int64) {
		sampled = 0
	}
	enabled := row["enabled"] == int64(1)
	status := "OK"
	switch {
	case !enabled || settings["enabled"] == false:
		status = "DISABLED"
	case field(row, "error") != "":
		status = "FAILED"
	case sampled == 0:
		status = "WAITING"
	case at-sampled > settings["intervalSeconds"].(int64)*2000 || row["baseline"] == int64(0):
		status = "STALE"
	}
	v := object{"serverId": row["id"], "enabled": enabled, "status": status, "interfaceName": row["interface_name"], "lastAttemptAt": row["attempt_at"], "error": row["error"], "metrics": nil, "sampledAt": nil}
	if sampled == 0 {
		return v, nil
	}
	v["sampledAt"] = sampled
	m, e := parseObject(row["metrics_json"])
	if e != nil || m == nil {
		return v, e
	}
	if summary {
		network := preferredInterface(m, field(row, "interface_name"))
		for _, pair := range []struct{ list, key, value string }{{"network", "name", network}, {"disks", "mount", "/"}} {
			selected := []any{}
			for _, v := range items(m[pair.list]) {
				if field(obj(v), pair.key) == pair.value {
					selected = append(selected, v)
				}
			}
			m[pair.list] = selected
		}
	}
	v["metrics"] = m
	return v, nil
}
func (a *API) hostMetrics(r chi.Router) {
	a.route(r, "GET", "monitoring/settings", 200, signed, func(q *request) (any, error) { return q.monitorSettings() })
	a.route(r, "GET", "monitoring/servers", 200, signed, func(q *request) (any, error) {
		p := q.URL.Query()
		summary := p.Get("summary")
		if p.Has("summary") && summary != "true" && summary != "false" {
			return nil, reject(400, "summary 参数无效")
		}
		settings, e := q.monitorSettings()
		if e != nil {
			return nil, e
		}
		rows, e := q.rows(latestHost + " order by s.id")
		if e != nil {
			return nil, e
		}
		at := now()
		for i, row := range rows {
			rows[i], e = latestHostView(row, settings, at, summary == "true")
			if e != nil {
				return nil, e
			}
		}
		return rows, nil
	})
	a.direct(r, "POST", "monitoring/servers/{id}/refresh", 201, operator, (*request).refreshHost)
	a.route(r, "GET", "monitoring/servers/{id}", 200, signed, hostTrend)
}
func hostTrend(q *request) (any, error) {
	id, e := resourceParam(q, "id")
	if e != nil {
		return nil, e
	}
	query := q.URL.Query()
	hours := int64(1)
	if query.Has("hours") {
		switch query.Get("hours") {
		case "1":
		case "24":
			hours = 24
		default:
			return nil, reject(400, "请选择 1 或 24 小时")
		}
	}
	metric := query.Get("metric")
	if query.Has("metric") && !slices.Contains([]string{"cpu", "memory", "disk", "rx", "tx"}, metric) {
		return nil, reject(400, "资源指标无效")
	}
	settings, e := q.monitorSettings()
	if e != nil {
		return nil, e
	}
	rows, e := q.rows(latestHost+" and s.id=?", id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "服务器不存在或已停用")
	}
	to := now()
	from := to - hours*3600000
	server, e := latestHostView(rows[0], settings, to, false)
	if e != nil {
		return nil, e
	}
	m, _ := server["metrics"].(object)
	nic := preferredInterface(m, field(server, "interfaceName"))
	if query.Has("interfaceName") {
		nic = query.Get("interfaceName")
	}
	mount := "/"
	if query.Has("mount") {
		mount = query.Get("mount")
	}
	// Stream rows from the driver so a single chart never retains full metric blobs.
	sql := "select at,metrics_json from monitor_samples where server_id=? and at>=?"
	args := []any{id, from}
	if metric != "" {
		sql += " and at<=?"
		args = append(args, to)
	}
	samples, e := q.db().QueryContext(q.Context(), q.bind(sql+" order by at,id"), args...)
	if e != nil {
		return nil, e
	}
	defer samples.Close()
	series := []object{}
	mounts, nics := []string{}, []string{}
	mountSeen, nicSeen := map[string]bool{}, map[string]bool{}
	for samples.Next() {
		var at int64
		var raw *string
		if e = samples.Scan(&at, &raw); e != nil {
			return nil, e
		}
		var m object
		if raw != nil {
			m, e = parseObject(*raw)
			if e != nil {
				return nil, e
			}
		}
		if metric == "" {
			series = append(series, object{"at": at, "metrics": m})
			continue
		}
		point := object{"at": at, "value": nil}
		for _, v := range items(m["disks"]) {
			d := obj(v)
			key := field(d, "mount")
			if !mountSeen[key] {
				mounts = append(mounts, key)
				mountSeen[key] = true
			}
			if metric == "disk" && key == mount {
				point["value"] = d["usedPercent"]
			}
		}
		baseline := m != nil && m["cpuPercent"] == nil
		for _, v := range items(m["network"]) {
			n := obj(v)
			key := field(n, "name")
			if !nicSeen[key] {
				nics = append(nics, key)
				nicSeen[key] = true
			}
			if n["rxBytesPerSecond"] != nil || n["txBytesPerSecond"] != nil {
				baseline = false
			}
			if key == nic && (metric == "rx" || metric == "tx") {
				point["value"] = n[metric+"BytesPerSecond"]
			}
		}
		switch metric {
		case "cpu":
			point["value"] = m["cpuPercent"]
		case "memory":
			mem := obj(m["memory"])
			total, _ := mem["totalBytes"].(float64)
			used, _ := mem["usedBytes"].(float64)
			if total > 0 {
				point["value"] = 100 * used / total
			}
		}
		if baseline {
			point["breakBefore"] = true
		}
		series = append(series, point)
	}
	if e = samples.Err(); e != nil {
		return nil, e
	}
	if metric == "" {
		return object{"server": server, "history": series}, nil
	}
	return object{"server": server, "from": from, "to": to, "series": series, "mounts": mounts, "interfaces": nics}, nil
}
