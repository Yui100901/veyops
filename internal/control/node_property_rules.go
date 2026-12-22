package control

import (
	"encoding/json"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const propertyRules = permitPath + "/property-rules"

func (a *API) propertyRuleRoutes(r chi.Router) {
	a.direct(r, "GET", propertyRules, 200, signed, signedSnapshot((*request).propertyRule))
	a.route(r, "POST", propertyRules, 201, signed, (*request).propertyRule)
	a.route(r, "PUT", propertyRules+"/{ruleId}", 200, signed, (*request).propertyRule)
	a.route(r, "DELETE", propertyRules+"/{ruleId}", 200, signed, (*request).propertyRule)
}

func (q *request) propertyRule() (any, error) {
	if !q.api.Plan.Has("telemetry") || !q.api.Plan.Has("events") || !q.api.Plan.Has("projects") {
		return nil, grantDenied()
	}
	if q.Method != "GET" {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
	}
	param := func(s string) string { return chi.URLParam(q.Request, s) }
	g, err := q.grantFor(param("projectId"), param("grantId"), q.user.ID, "SUBSCRIBE")
	if err != nil || len(g.Targets) == 0 || len(g.Fields) == 0 {
		return nil, grantDenied()
	}
	cap, err := q.nodeCapability(g.Capability.ID, g.Capability.Version)
	if err != nil || cap.Direction != "REPORT" {
		return nil, grantDenied()
	}
	fields := make([]nodeField, 0, len(g.Fields))
	for _, f := range cap.Fields {
		if slices.Contains(g.Fields, f.Key) && f.Type != "credential" {
			fields = append(fields, nodeField{Key: f.Key, Label: f.Label, Type: f.Type, Unit: f.Unit})
		}
	}
	if q.Method == "GET" {
		return q.propertyRuleList(g, fields)
	}
	id := param("ruleId")
	if q.Method == "DELETE" {
		res, e := q.exec("delete from property_rules where id=? and user_id=? and grant_id=? and grant_revision=? and project_id=? and enabled=0", id, g.Subject, g.ID, g.Revision, g.Project)
		if e != nil {
			return nil, e
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, reject(409, "仅能删除已停用的当前规则")
		}
		return object{"id": id}, q.audit("PROPERTY_RULE_DELETE", "PROPERTY_RULE", id, object{"grantId": g.ID})
	}
	body, err := q.nodeBody("condition", "enabled", "expectedRevision")
	if err != nil {
		return nil, err
	}
	var c propertyCondition
	enabled, ok := body["enabled"].(bool)
	if !ok || nodeDecode(body["condition"], &c) != nil || !slices.ContainsFunc(fields, c.valid) {
		return nil, reject(400, "请检查授权字段、条件、触发和恢复阈值及时间范围")
	}
	revision, at := int64(1), now()
	reason := "CREATED"
	if id == "" {
		if _, ok := body["expectedRevision"]; ok {
			return nil, reject(400, "新建时无需修订号")
		}
		var n int
		if err = q.row("select count(*) from property_rules where grant_id=? and grant_revision=?", g.ID, g.Revision).Scan(&n); err != nil {
			return nil, err
		}
		if n >= 32 {
			return nil, reject(409, "每个订阅授权最多可设置 32 条属性规则")
		}
		id = uuid.NewString()
		if _, err = q.exec(`insert into property_rules(id,project_id,user_id,grant_id,grant_revision,revision,enabled,field_key,settings_json,created_at,updated_at)
 values(?,?,?,?,?,?,?,?,?,?,?)`, id, g.Project, g.Subject, g.ID, g.Revision, revision, nodeBit(enabled), c.Field, encode(c), at, at); err != nil {
			return nil, err
		}
	} else {
		old := nodeInt(body["expectedRevision"])
		if old < 1 || old >= 1<<31-1 {
			return nil, reject(400, "请指定原修订号")
		}
		revision = int64(old + 1)
		result, e := q.exec(`update property_rules set revision=?,enabled=?,field_key=?,settings_json=?,updated_at=?
 where id=? and user_id=? and grant_id=? and grant_revision=? and project_id=? and revision=?`, revision, nodeBit(enabled), c.Field, encode(c), at, id, g.Subject, g.ID, g.Revision, g.Project, old)
		if e != nil {
			return nil, e
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return nil, reject(409, "规则或授权已变更，请刷新后重试")
		}
		reason = "REVISION"
	}
	state := propertyWindow{Status: "UNKNOWN", Reason: reason}
	if !enabled {
		state.Status, state.Reason = "DISABLED", "DISABLED"
	}
	for _, target := range g.Targets {
		if _, err = q.exec(`insert into property_rule_states(rule_id,node_id,capability_id,capability_version,revision,state_json,expires_at,next_at)
 values(?,?,?,?,?,?,0,0) on conflict(rule_id,node_id) do update set revision=excluded.revision,state_json=excluded.state_json,expires_at=0,next_at=0`, id, target, g.Capability.ID, g.Capability.Version, revision, encode(state)); err != nil {
			return nil, err
		}
	}
	return object{"id": id, "revision": revision, "enabled": enabled}, q.audit("PROPERTY_RULE_SAVE", "PROPERTY_RULE", id, object{"grantId": g.ID, "projectId": g.Project, "condition": c, "revision": revision, "enabled": enabled, "reset": state.Reason})
}

func (q *request) propertyRuleList(g *projectGrant, fields []nodeField) (any, error) {
	rows, err := q.rows(`select r.id,r.enabled,r.revision,r.settings_json,r.updated_at,s.node_id,s.state_json,n.name from property_rules r
 join property_rule_states s on s.rule_id=r.id and s.revision=r.revision join nodes n on n.id=s.node_id
 where r.grant_id=? and r.grant_revision=? and r.user_id=? and r.project_id=? order by r.created_at desc,r.id,n.name,s.node_id`, g.ID, g.Revision, g.Subject, g.Project)
	if err != nil {
		return nil, err
	}
	out := []object{}
	stamp := now()
	for _, row := range rows {
		id := field(row, "id")
		if len(out) == 0 || out[len(out)-1]["id"] != id {
			var c propertyCondition
			if err = json.Unmarshal([]byte(field(row, "settings_json")), &c); err != nil {
				return nil, err
			}
			out = append(out, object{"id": id, "revision": row["revision"], "enabled": row["enabled"] == int64(1), "condition": c, "updatedAt": row["updated_at"], "states": []object{}})
		}
		var w propertyWindow
		if err = json.Unmarshal([]byte(field(row, "state_json")), &w); err != nil {
			return nil, err
		}
		w.expire(stamp)
		w.Base, w.Candidate, w.PendingOperation = "", "", ""
		rule := out[len(out)-1]
		rule["states"] = append(rule["states"].([]object), object{"nodeId": row["node_id"], "name": row["name"], "window": w})
	}
	return object{"items": out, "fields": fields}, nil
}
