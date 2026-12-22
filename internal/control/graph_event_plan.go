package control

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

const flowEventKind = "RESOURCE_EVENT"
const flowEventDepth = 6

type flowEventSpec struct {
	Role        string `json:"roleId,omitempty"`
	Name        string `json:"name"`
	Entry       string `json:"flowId"`
	Version     int64  `json:"version"`
	Origin      string `json:"origin"`
	Topic       string `json:"eventType"`
	TypeVersion int    `json:"typeVersion"`
	Grant       string `json:"grantId,omitempty"`
	Resource    string `json:"resourceId,omitempty"`
	Property    string `json:"propertyRuleId,omitempty"`
	SourceEntry string `json:"sourceFlowId,omitempty"`
	Field       string `json:"field,omitempty"`
	Age         int64  `json:"maxAgeSeconds"`
	Cooldown    int64  `json:"reentrySeconds"`
}

// A rule seals the selected entry and authorized source at the same time.
// Nothing in a device envelope is copied into the rule or target selection.
type flowEventBinding struct {
	ScenePlans       map[string]sceneEventPlan `json:"scenePlans,omitempty"`
	Spec             flowEventSpec             `json:"rule"`
	Plan             string                    `json:"planPin"`
	Scope            string                    `json:"scope"`
	Kind             string                    `json:"sourceKind"`
	Targets          []string                  `json:"targets"`
	Capability       nodeCapabilityRef         `json:"capability"`
	GrantRevision    int64                     `json:"grantRevision"`
	PropertyRevision int64                     `json:"propertyRevision,omitempty"`
	ValueType        string                    `json:"valueType,omitempty"`
}

func (q *request) eventBinding(project string, s flowEventSpec) (flowEventBinding, error) {
	b := flowEventBinding{Spec: s}
	if !q.api.Plan.Has("flows") || !q.api.Plan.Has("events") || !q.api.Plan.Has("projects") {
		return b, reject(409, "执行链或事件模块未启用")
	}
	actor, scope, err := q.grantActor(project, q.user.ID)
	if err != nil || actor.Role != "ADMIN" || actor.Restricted {
		return b, grantDenied()
	}
	b.Scope = scope
	bad := reject(400, "请检查订阅来源、授权、事件类型、版本及字段")
	if strings.TrimSpace(s.Name) == "" || !validTriggerText(s.Name, 100) || !flowPath.MatchString(s.Entry) || s.Version < 1 || !eventName.MatchString(s.Topic) || s.TypeVersion < 1 || s.TypeVersion > 1000000 || s.Age < 1 || s.Age > eventLiveWindow/1000 || s.Cooldown < 0 || s.Cooldown > 86400 {
		return b, bad
	}
	if s.Property != "" && s.Origin != "PROPERTY" || s.SourceEntry != "" && (s.Origin != "DELIVERY" && s.Origin != "FLOW" || !flowPath.MatchString(s.SourceEntry)) {
		return b, bad
	}
	if s.Origin == "DEVICE" && !strings.HasPrefix(s.Topic, "device.") || s.Origin == "LOG" && !strings.HasPrefix(s.Topic, "log.") {
		return b, bad
	}
	if s.Origin == "LOG" && !q.api.Plan.Has("logs") {
		return b, grantDenied()
	}
	if s.Role != "" && (s.Grant == "" || !nodeKey.MatchString(s.Role)) {
		return b, bad
	}
	if s.Grant != "" {
		if !slices.Contains([]string{"DEVICE", "PROPERTY", "LOG", "PRESENCE"}, s.Origin) {
			return b, bad
		}
		g, e := q.grantFor(project, s.Grant, q.user.ID, "SUBSCRIBE")
		if e != nil || len(g.Targets) == 0 {
			return b, grantDenied()
		}
		b.Kind, b.GrantRevision, b.Capability, b.Targets = "NODE", g.Revision, g.Capability, g.Targets
		if s.Resource != "" {
			if !slices.Contains(g.Targets, s.Resource) {
				return b, grantDenied()
			}
			b.Targets = []string{s.Resource}
		}
		switch s.Origin {
		case "PRESENCE":
			if s.TypeVersion != 1 || !slices.Contains([]string{"node.online", "node.offline"}, s.Topic) || s.Field != "" {
				return b, bad
			}
		case "LOG":
			if s.Field != "" {
				return b, bad
			}
		case "PROPERTY":
			if !q.api.Plan.Has("telemetry") || s.TypeVersion != 1 || s.Property == "" {
				return b, bad
			}
			rows, e := q.rows(`select field_key,settings_json,revision from property_rules
    where id=? and grant_id=? and grant_revision=? and user_id=? and project_id=? and enabled=1`, s.Property, g.ID, g.Revision, g.Subject, g.Project)
			if e != nil {
				return b, e
			}
			if len(rows) != 1 {
				return b, reject(403, "属性规则已停用或不属于当前授权")
			}
			var c propertyCondition
			if e = json.Unmarshal([]byte(field(rows[0], "settings_json")), &c); e != nil {
				return b, e
			}
			if s.Field != "" && s.Field != c.Field || c.Mode == "CHANGE" && s.Topic != "property.changed" || c.Mode != "CHANGE" && !slices.Contains([]string{"property.triggered", "property.recovered", "property.reminder"}, s.Topic) || s.Topic == "property.reminder" && c.Reminder == 0 {
				return b, bad
			}
			b.PropertyRevision = rows[0]["revision"].(int64)
		}
		if s.Field != "" {
			if !slices.Contains(g.Fields, s.Field) {
				return b, grantDenied()
			}
			cap, e := q.nodeCapability(g.Capability.ID, g.Capability.Version)
			if e != nil {
				return b, e
			}
			b.ValueType = resourceFieldKind(cap.Fields, s.Field)
			if b.ValueType == "" {
				return b, bad
			}
		}
		return b, nil
	}
	if s.Field != "" {
		return b, bad
	}
	switch s.Origin {
	case "DELIVERY", "FLOW":
		family, outcome, _ := strings.Cut(s.Topic, ".")
		if s.TypeVersion != 1 || s.Resource != "" || !slices.Contains([]string{"succeeded", "failed", "cancelled"}, outcome) {
			return b, bad
		}
		if s.Origin == "FLOW" && family != "flow" || s.Origin == "DELIVERY" && (!q.api.Plan.Has("delivery") || !slices.Contains([]string{"build", "release", "rollback"}, family)) {
			return b, bad
		}
		b.Kind, b.Targets = "PROJECT", []string{project}
	case "MONITOR", "LOG":
		if !q.api.Plan.Has("monitor") || s.Resource == "" || s.Origin == "MONITOR" && (s.TypeVersion != 1 || !strings.HasPrefix(s.Topic, "service.")) {
			return b, bad
		}
		var n int
		if err = q.row(`select count(*) from service_monitors m join services s on s.id=m.service_id where m.id=? and m.project_id=? and s.archived_at is null`, s.Resource, project).Scan(&n); err != nil {
			return b, err
		}
		if n != 1 {
			return b, grantDenied()
		}
		b.Kind, b.Targets = "MONITOR", []string{s.Resource}
	default:
		return b, bad
	}
	return b, nil
}

func (q *request) planEventRule(project, id string, revision int64, b flowEventBinding, scene string, commit bool) (graphStart, *controlRunPlan, string, error) {
	var in graphStart
	row, e := q.graphRowFor(project)
	if e != nil {
		return in, nil, "", e
	}
	s := b.Spec
	if row["publishedVersion"] != s.Version {
		return in, nil, "", reject(409, "入口发布版本已变化，请重新确认规则")
	}
	def, e := q.triggerDefinition(project, s.Version, false)
	if e != nil {
		return in, nil, "", e
	}
	flow, e := triggerFlow(def, s.Entry)
	if e != nil {
		return in, nil, "", e
	}
	if s.SourceEntry != "" {
		if _, e = triggerFlow(def, s.SourceEntry); e != nil {
			return in, nil, "", reject(409, "项目中没有所选事件来源入口")
		}
	}
	if !platformEntry(flow, graphStart{}) {
		return in, nil, "", reject(409, "资源事件入口只接受平台步骤与已授权的资源操作，不能直接启动远程命令")
	}
	for _, n := range items(flow["nodes"]) {
		if at(n, "type") == "RESOURCE_ACTION" && s.Cooldown == 0 {
			return in, nil, "", reject(400, "有设备动作的规则必须设置重入间隔")
		}
		for _, x := range items(at(n, "reads")) {
			if at(x, "from") != "EVENT" {
				continue
			}
			key := field(obj(x), "key")
			if slices.Contains([]string{"number", "text", "boolean"}, key) && key != strings.ToLower(b.ValueType) {
				return in, nil, "", reject(400, "请为入口映射匹配类型的事件字段")
			}
		}
	}
	r := &graphRule{sceneID: scene, id: id, project: project, graph: field(row, "id"), flow: s.Entry, name: s.Name, kind: flowEventKind, version: s.Version, updated: revision, actor: q.user.ID, enabled: true, cfg: object{}}
	in, plans, pin, e := q.triggerPlans(r, def, nil, commit)
	if e != nil {
		return in, nil, "", e
	}
	if len(plans) != 1 || plans[0].server != "" {
		return in, nil, "", controlRunUnavailable()
	}
	if e = q.checkProductionBoundary(in, plans[0]); e != nil {
		return in, nil, "", e
	}
	return in, plans[0], pin, nil
}

func (b flowEventBinding) values(v resourceEvent, at int64) (object, error) {
	s := b.Spec
	if s.Origin != v.Origin || s.Topic != v.Type || s.TypeVersion != v.Version || b.Capability != v.Capability || b.Kind != v.Source.Kind || !slices.Contains(b.Targets, v.Source.ID) {
		return nil, reject(403, "来源、能力版本或事件类型不匹配")
	}
	if s.Property != "" && (v.Evidence["ruleId"] != s.Property || v.Evidence["ruleRevision"] != float64(b.PropertyRevision)) || s.SourceEntry != "" && v.Data["entryId"] != s.SourceEntry {
		return nil, reject(409, "来源入口或属性规则修订不匹配")
	}
	values := object{"kind": flowEventKind, "eventId": v.ID, "eventSource": v.Origin, "eventType": v.Type, "sourceKind": v.Source.Kind, "resourceId": v.Source.ID, "typeVersion": v.Version, "traceId": v.Trace, "level": v.Level, "occurredAt": v.Occurred, "triggeredAt": at, "depth": v.Depth, "quality": "GOOD"}
	if v.Capability.ID != "" {
		values["capabilityId"], values["capabilityVersion"] = v.Capability.ID, v.Capability.Version
	}
	if v.Cause != "" {
		values["causeId"] = v.Cause
	}
	if s.Field != "" {
		value := v.Data[s.Field]
		if !flowsteps.Scalar(b.ValueType, value) || flowsteps.Sensitive(value) {
			return nil, reject(409, "映射字段缺失、类型不匹配或含敏感内容")
		}
		values[strings.ToLower(b.ValueType)] = value
	}
	return values, nil
}
