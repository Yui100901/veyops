package control

import (
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"slices"
)

var configurationFields = []string{"distribution", "kernel", "architecture", "processors", "memory", "swap", "cgroup", "docker", "compose"}

func (q *request) lockedBaseline(group string) (object, error) {
	// Nest's scheduled sampler and baseline editor take the same guard.
	if _, e := q.exec("update configuration_schedule_guard set id=1 where id=1"); e != nil {
		return nil, e
	}
	rows, e := q.rows("select baseline_json from configuration_baselines where group_id=? and current_version=1", group)
	if e != nil || len(rows) == 0 {
		return nil, e
	}
	return parseObject(rows[0]["baseline_json"])
}
func nextInspection(at int64, interval any) any {
	if minutes, ok := interval.(float64); ok {
		return at + int64(minutes)*60000
	}
	return nil
}
func (a *API) baselineWrites(r chi.Router) {
	a.route(r, "POST", "configuration-inspections/baselines/{group}", 201, operator, confirmBaseline)
	a.route(r, "POST", "configuration-inspections/baselines/{group}/schedule/preview", 200, operator, setBaselineInterval)
	a.route(r, "PATCH", "configuration-inspections/baselines/{group}/schedule", 200, operator, setBaselineInterval)
}
func confirmBaseline(q *request) (any, error) {
	group, e := resourceParam(q, "group")
	if e != nil {
		return nil, e
	}
	o, e := q.body("expectedVersion", "reportId", "referenceServerId", "confirmed", "intervalMinutes", "fields")
	if e != nil {
		return nil, e
	}
	if o["confirmed"] != true || !inRange(o["expectedVersion"], 0, 2147483646, true) {
		return nil, reject(400, "请确认基线和预期版本")
	}
	for _, key := range []string{"reportId", "referenceServerId"} {
		id := field(o, key)
		if _, e := uuid.Parse(id); e != nil || len(id) != 36 {
			return nil, reject(400, "报告或主机标识无效")
		}
	}
	interval, set := o["intervalMinutes"]
	if interval != nil && !inRange(interval, 1, 10080, true) {
		return nil, reject(400, "无效的盘点周期")
	}
	keys := []string{}
	for _, v := range items(o["fields"]) {
		s, _ := v.(string)
		if !slices.Contains(configurationFields, s) || slices.Contains(keys, s) {
			return nil, reject(400, "无效的盘点字段")
		}
		keys = append(keys, s)
	}
	if len(keys) == 0 {
		return nil, reject(400, "请选择盘点字段")
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	if _, e = q.serverGroupIDs([]string{group}, false); e != nil {
		return nil, e
	}
	current, e := q.lockedBaseline(group)
	if e != nil {
		return nil, e
	}
	rows, e := q.rows("select report_json from configuration_inspections where id=?", o["reportId"])
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "配置盘点不存在")
	}
	report, e := parseObject(rows[0]["report_json"])
	if e != nil {
		return nil, e
	}
	if report["groupId"] != group {
		return nil, reject(400, "请选择本组的盘点记录")
	}
	expected := o["expectedVersion"].(float64)
	var version any = float64(0)
	if current != nil {
		version = current["version"]
	}
	if version != expected || report["groupVersionAtSampling"] != expected {
		return nil, reject(409, "基线版本已变更，请重新盘点后确认")
	}
	if current != nil {
		if set && interval != current["intervalMinutes"] {
			return nil, reject(409, "请在采样周期设置中修改定时盘点")
		}
		interval = current["intervalMinutes"]
	}
	rows, e = q.rows("select g.name from server_group_members m join servers s on s.id=m.server_id join server_groups g on g.id=m.group_id where m.group_id=? and m.server_id=? and s.is_active=1", group, o["referenceServerId"])
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(409, "参考服务器已移出分组或不可用")
	}
	var reference object
	for _, v := range items(report["hosts"]) {
		if h := obj(v); h["serverId"] == o["referenceServerId"] {
			reference = h
			break
		}
	}
	values := object{}
	for _, v := range items(reference["fields"]) {
		f := obj(v)
		s := field(f, "key")
		if slices.Contains(keys, s) && f["actual"] != nil {
			values[s] = f["actual"]
		}
	}
	if len(values) != len(keys) {
		return nil, reject(400, "参考服务器在本次盘点没有完整的所选字段")
	}
	at := now()
	baseline := object{"groupId": group, "groupName": rows[0]["name"], "version": expected + 1, "fields": keys, "values": values, "referenceServerId": o["referenceServerId"], "referenceServerName": reference["name"], "reportId": report["id"], "confirmedAt": at, "intervalMinutes": interval}
	if current != nil {
		if _, e = q.exec("update configuration_baselines set current_version=0,next_at=null where group_id=? and version=?", group, expected); e != nil {
			return nil, e
		}
	}
	if _, e = q.exec("insert into configuration_baselines(group_id,version,current_version,baseline_json,interval_minutes,next_at) values(?,?,1,?,?,?)", group, expected+1, encode(baseline), interval, nextInspection(at, interval)); e != nil {
		return nil, e
	}
	return baseline, q.audit("configuration.baseline.confirm", "server-group", group, object{"version": expected + 1, "reportId": report["id"], "referenceServerId": o["referenceServerId"]})
}
func setBaselineInterval(q *request) (any, error) {
	group, e := resourceParam(q, "group")
	if e != nil {
		return nil, e
	}
	o, e := q.body("expectedVersion", "expectedIntervalMinutes", "intervalMinutes", "expectedTargetHash")
	if e != nil {
		return nil, e
	}
	if !inRange(o["expectedVersion"], 1, 2147483647, true) {
		return nil, reject(400, "无效的基线版本")
	}
	for _, k := range []string{"expectedIntervalMinutes", "intervalMinutes"} {
		v, ok := o[k]
		if !ok || v != nil && !inRange(v, 1, 10080, true) {
			return nil, reject(400, "无效的盘点周期")
		}
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	if o["intervalMinutes"] != nil {
		if _, e = q.serverGroupIDs([]string{group}, false); e != nil {
			return nil, e
		}
	}
	baseline, e := q.lockedBaseline(group)
	if e != nil {
		return nil, e
	}
	if baseline == nil {
		return nil, reject(404, "该分组尚无已确认基线")
	}
	if baseline["version"] != o["expectedVersion"] || baseline["intervalMinutes"] != o["expectedIntervalMinutes"] {
		return nil, reject(409, "基线或采样周期已变更，请刷新后重试")
	}
	interval := o["intervalMinutes"]
	if q.Method == "POST" || baseline["pausedReason"] != nil && interval != nil {
		if interval == nil {
			return nil, reject(400, "请设置盘点周期")
		}
		g, err := q.nodeGroup(group, true)
		if err != nil {
			return nil, err
		}
		targets, err := q.fileRoster(group, nil)
		if err != nil {
			return nil, err
		}
		for _, h := range targets {
			if h.CredentialID == "" || h.Fingerprint == "" || h.Nonce == "" {
				return nil, reject(409, "请先修复组内 SSH 接入配置")
			}
		}
		v, err := targetPreview(targets, nil)
		if err != nil {
			return nil, err
		}
		v["targetHash"] = selectionHash([]any{group, g.MemberRevision, baseline, interval, v["targetHash"]})
		if q.Method == "POST" {
			return v, nil
		}
		if v["targetHash"] != o["expectedTargetHash"] {
			return nil, reject(409, "请重新预览并确认盘点名单")
		}
		delete(baseline, "pausedReason")
		delete(baseline, "pausedIntervalMinutes")
		if e = q.audit("configuration.baseline.resume", "server-group", group, object{"version": baseline["version"], "intervalMinutes": interval}); e != nil {
			return nil, e
		}
	}
	if baseline["intervalMinutes"] == interval {
		return baseline, nil
	}
	baseline["intervalMinutes"] = interval
	if _, e = q.exec("update configuration_baselines set baseline_json=?,interval_minutes=?,next_at=? where group_id=? and version=?", encode(baseline), interval, nextInspection(now(), interval), group, baseline["version"]); e != nil {
		return nil, e
	}
	return baseline, q.audit("configuration.baseline.schedule", "server-group", group, object{"intervalMinutes": interval, "version": baseline["version"]})
}
