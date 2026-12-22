package control

import (
	"encoding/json"
	"strings"
)

// A pending confirmation cannot outlive a stop/start of its provider.
// Existing confirmations still resolve to their original task for lookup.
func (q *request) checkPreviewModules(plan nodeActionPlan, created int64) error {
	if q.api.Plan.Revision() == 0 {
		return nil
	}
	used := map[string]bool{"actions": true}
	if plan.Permit != nil {
		used["projects"] = true
	}
	if plan.Kind == "COMMAND" {
		used["operations"] = true
	}
	for _, identity := range plan.Identities {
		if len(identity.Routes) == 0 {
			used["https"] = true
		}
		for _, r := range identity.Routes {
			used[strings.ToLower(r.Protocol)] = true
		}
	}
	rows, e := q.rows("select affected_json from module_changes where action='DISABLE' and created_at>=?", created)
	if e != nil {
		return e
	}
	for _, r := range rows {
		var names []string
		if e = json.Unmarshal([]byte(field(r, "affected_json")), &names); e != nil {
			return e
		}
		for _, name := range names {
			if used[name] {
				return actionConflict("PREVIEW_STALE", "预览后模块已停用过，请重新核对目标", nil)
			}
		}
	}
	return nil
}

func (q *request) checkDrainReceipt(protocol, op string) error {
	p := q.api.Plan
	if !p.Draining(protocol) && !p.Draining("actions") {
		return nil
	}
	var ok bool
	e := q.row(`select exists(select 1 from module_drain_work d join node_action_targets t on d.work_id=t.task_id
 where d.kind='TASK' and d.revision=? and t.operation_id=? and t.sent_at is not null)`, p.Revision(), op).Scan(&ok)
	if e != nil {
		return e
	}
	if !ok {
		return reject(403, "仅接收本次排空中已发送操作的回执")
	}
	return nil
}
