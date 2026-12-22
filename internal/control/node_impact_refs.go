package control

import (
	"maps"
	"slices"
)

// Only typed target references participate. Do not expose plan parameters,
// task payloads, connection details or baseline samples in a change preview.
func (q *request) automationImpacts(p *nodeImpact, groups map[string]string, nodes map[string]bool) error {
	rows, e := q.rows("select id,name,revision,status,config_json,approved_targets_json from operation_schedules where status<>'DELETED' order by id")
	if e != nil {
		return e
	}
	for _, s := range rows {
		config, e := parseObject(s["config_json"])
		if e != nil {
			return e
		}
		approved, e := parseObject(s["approved_targets_json"])
		if e != nil {
			return e
		}
		reason := ""
		for _, v := range items(at(config, "target", "groupIds")) {
			if msg := groups[identity(v)]; msg != "" {
				reason = msg
				break
			}
		}
		if reason == "" {
			for _, v := range items(approved["ids"]) {
				if nodes[identity(v)] {
					reason = "已确认节点的状态、身份或所需能力已变化"
					break
				}
			}
		}
		if reason == "" {
			continue
		}
		ref := selectFields(s, "id", "name", "revision", "status")
		ref["reason"] = reason
		ref["willPause"] = s["status"] == "ENABLED"
		p.Schedules = append(p.Schedules, ref)
	}
	if len(groups) == 0 {
		return nil
	}
	rows, e = q.rows(`select group_id as id,version,interval_minutes as "intervalMinutes",baseline_json
    from configuration_baselines where current_version=1 and group_id in (`+q.listParam()+") order by group_id", encode(slices.Sorted(maps.Keys(groups))))
	if e != nil {
		return e
	}
	for _, b := range rows {
		data, e := parseObject(b["baseline_json"])
		if e != nil {
			return e
		}
		ref := selectFields(b, "id", "version", "intervalMinutes")
		ref["willPause"] = b["intervalMinutes"] != nil
		ref["reason"] = groups[field(b, "id")]
		ref["pausedReason"] = data["pausedReason"]
		ref["revision"] = tokenHash(field(b, "baseline_json"))
		p.Baselines = append(p.Baselines, ref)
	}
	return nil
}

func (q *request) groupReferences(p *nodeImpact, group string) error {
	projects, e := q.targetReferences("SERVER_GROUP", group, false)
	if e != nil {
		return e
	}
	for _, pr := range projects {
		for _, r := range pr["references"].([]object) {
			ref := selectFields(r, "sourceKind", "sourceId", "label", "state", "version", "revision", "blockedReason")
			ref["groupId"], ref["projectId"], ref["projectName"] = group, pr["id"], pr["name"]
			switch r["state"] {
			case "HISTORY", "PENDING":
				p.Frozen = append(p.Frozen, ref)
			default:
				ref["blocksRemoval"] = r["state"] == "RUNNABLE" || r["state"] == "CONFIGURED"
				p.Projects = append(p.Projects, ref)
			}
		}
	}
	for _, s := range []struct{ kind, table string }{
		{"WINDOW", "maintenance_windows where scope_type='GROUP' and scope_id=?"},
		{"INSPECTION", "configuration_inspections where group_id=?"},
	} {
		var n int
		var latest int64
		if e = q.row("select count(*),coalesce(max(created_at),0) from "+s.table, group).Scan(&n, &latest); e != nil {
			return e
		}
		if n > 0 {
			p.Frozen = append(p.Frozen, object{"groupId": group, "sourceKind": s.kind, "count": n, "latestAt": latest})
		}
	}
	rows, e := q.rows("select id,payload_json from tasks where payload_json like ? and deleted_at is null order by created_at desc,id", "%"+group+"%")
	if e != nil {
		return e
	}
	n := 0
	for _, r := range rows {
		t, e := parseObject(r["payload_json"])
		if e != nil {
			return e
		}
		if slices.Contains(items(at(t, "commandSelection", "targets", "groupIds")), any(group)) {
			n++
		}
	}
	if n > 0 {
		p.Frozen = append(p.Frozen, object{"groupId": group, "sourceKind": "TASK", "count": n})
	}
	return nil
}

func (q *request) pauseNodeAutomation(p nodeImpact) error {
	for _, s := range p.Schedules {
		if s["willPause"] != true {
			continue
		}
		reason := field(s, "reason") + "，请重新预览计划后启用"
		result, e := q.exec(`update operation_schedules set status='PAUSED',status_reason=?,next_run_at=null,revision=revision+1,updated_at=?
     where id=? and revision=? and status='ENABLED'`, reason, now(), s["id"], s["revision"])
		if e != nil {
			return e
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return reject(409, "计划已更新，请重新核对影响")
		}
		if _, e = q.exec("update operation_schedule_runs set status='SKIPPED',reason=? where schedule_id=? and status='AWAITING_CONFIRMATION'", reason, s["id"]); e != nil {
			return e
		}
		if e = q.audit("schedule.pause", "operation-schedule", s["id"], object{"reason": reason, "revision": s["revision"]}); e != nil {
			return e
		}
	}
	for _, b := range p.Baselines {
		if b["willPause"] != true {
			continue
		}
		id := field(b, "id")
		baseline, e := q.lockedBaseline(id)
		if e != nil {
			return e
		}
		if baseline == nil {
			return reject(409, "基线已更新，请重新核对影响")
		}
		baseline["pausedReason"] = field(b, "reason") + "，请核对完整分组后恢复定期盘点"
		baseline["pausedIntervalMinutes"] = b["intervalMinutes"]
		baseline["intervalMinutes"] = nil
		res, e := q.exec(`update configuration_baselines set interval_minutes=null,next_at=null,baseline_json=?
    where group_id=? and current_version=1 and version=? and interval_minutes=?`, encode(baseline), id, b["version"], b["intervalMinutes"])
		if e != nil {
			return e
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return reject(409, "基线已更新，请重新核对影响")
		}
		if e = q.audit("configuration.baseline.pause", "server-group", id, object{"reason": baseline["pausedReason"], "version": b["version"]}); e != nil {
			return e
		}
	}
	return nil
}
