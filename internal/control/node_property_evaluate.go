package control

import (
	"encoding/json"
	"slices"
)

// Called after the per-binding latest row has been locked. Each sample,
// updated cursor and optional event (including fan-out) share one commit.
func (q *request) evaluateProperties(m deviceMessage, b nodeBinding, data object, info map[string]propertySample, advanced, live []string) error {
	if !q.api.Plan.Has("events") || !q.api.Plan.Has("projects") || !q.api.Plan.Has("telemetry") {
		return nil
	}
	query := `select r.id,r.revision,r.project_id,r.user_id,r.grant_id,r.grant_revision,r.settings_json,r.field_key,s.state_json from property_rule_states s
 join property_rules r on r.id=s.rule_id and r.revision=s.revision
 join project_resource_grants g on g.id=r.grant_id and g.revision=r.grant_revision and g.status='ACTIVE'
 where s.node_id=? and s.capability_id=? and s.capability_version=? and r.enabled=1 and r.updated_at<=?
 order by r.id`
	if q.api.Database.Dialect == "postgres" {
		query += " for update of s"
	}
	rows, err := q.rows(query, m.Node, m.Ref.ID, m.Ref.Version, m.Observed)
	if err != nil {
		return err
	}
	checked := map[string]bool{}
	for _, r := range rows {
		key, id, grant := field(r, "field_key"), field(r, "id"), field(r, "grant_id")
		if !slices.Contains(advanced, key) {
			continue
		}
		var c propertyCondition
		var w propertyWindow
		if err = json.Unmarshal([]byte(field(r, "settings_json")), &c); err != nil {
			return err
		}
		if err = json.Unmarshal([]byte(field(r, "state_json")), &w); err != nil {
			return err
		}
		if m.Observed <= w.Observed {
			continue
		}
		index := slices.IndexFunc(b.Fields, c.valid)
		if index < 0 {
			continue
		}
		allowed, ok := checked[grant]
		if !ok {
			g, e := q.grantFor(field(r, "project_id"), grant, field(r, "user_id"), "SUBSCRIBE")
			allowed = e == nil && g.Revision == r["grant_revision"] && g.Capability == m.Ref && slices.Contains(g.Targets, m.Node)
			checked[grant] = allowed
		}
		if !allowed {
			w.interrupt("REVOKED")
		} else if event := w.observe(c, info[key], data[key], slices.Contains(live, key), b.Fields[index].period(int64(b.Interval))); event != "" {
			level := "WARNING"
			if event == "property.recovered" {
				level = "RECOVERY"
			} else if event == "property.changed" {
				level = "INFO"
			}
			evidence := object{"ruleId": id, "ruleRevision": r["revision"], "field": key, "cycle": w.Cycle, "messageId": m.Message, "reason": w.Reason}
			if m.Operation != "" {
				evidence["operationId"] = m.Operation
			}
			v := resourceEvent{Source: newResourceRef("NODE", m.Node), Capability: m.Ref, Project: field(r, "project_id"),
				Key: tokenHash(encode([]any{id, r["revision"], m.Message, event})), Origin: "PROPERTY", Type: event, Level: level,
				Occurred: m.Observed, Received: m.Received, Live: true, Data: object{key: data[key]}, Evidence: evidence}
			if _, err = q.publishResourceEvent(&v); err != nil {
				return err
			}
		}
		if err = q.savePropertyWindow(id, m.Node, r["revision"], w); err != nil {
			return err
		}
	}
	return nil
}

func (q *request) savePropertyWindow(rule, node string, revision any, w propertyWindow) error {
	_, err := q.exec("update property_rule_states set state_json=?,expires_at=?,next_at=? where rule_id=? and node_id=? and revision=?", encode(w), w.Expires, w.Next, rule, node, revision)
	return err
}

func (q *request) expirePropertyWindows(at int64) error {
	query := `select rule_id,node_id,revision,state_json from property_rule_states where expires_at>0 and expires_at<=? order by expires_at,rule_id,node_id limit 500`
	if q.api.Database.Dialect == "postgres" {
		query += " for update skip locked"
	}
	rows, err := q.rows(query, at)
	if err != nil {
		return err
	}
	for _, r := range rows {
		var w propertyWindow
		if err = json.Unmarshal([]byte(field(r, "state_json")), &w); err != nil {
			return err
		}
		if w.expire(at) {
			if err = q.savePropertyWindow(field(r, "rule_id"), field(r, "node_id"), r["revision"], w); err != nil {
				return err
			}
		}
	}
	return nil
}
