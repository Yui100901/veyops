package control

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
)

// EventSweep serializes each consumer revision, but a slow or failed
// subscriber never claims the deliveries of another subscriber.
func (q *request) dispatchEventFlow(v resourceEvent, work object, at int64) (eventResult, error) {
	if !q.api.Plan.Has("flows") || !q.api.Plan.Has("events") || !q.api.Plan.Has("projects") {
		return eventResult{status: "SUPPRESSED", reason: "执行链或项目模块未启用"}, nil
	}
	scoped := *q
	scoped.user = User{ID: field(work, "user_id")}
	result, err := scoped.admitEventFlow(v, work, at)
	var issue *problem
	if err != nil && errors.As(err, &issue) && issue.status < 500 {
		// A later admission check may fail after the ledger was reserved.
		// Keep only the delivery outcome, never an incomplete run.
		if _, e := q.exec("rollback to savepoint event_delivery"); e != nil {
			return eventResult{}, e
		}
		return eventResult{status: "SUPPRESSED", reason: issue.message}, nil
	}
	return result, err
}

func (q *request) admitEventFlow(v resourceEvent, work object, at int64) (eventResult, error) {
	var b flowEventBinding
	var empty eventResult
	if e := json.Unmarshal([]byte(field(work, "settings_json")), &b); e != nil {
		return empty, e
	}
	id, project, revision := field(work, "id"), field(work, "project_id"), work["revision"].(int64)
	s := b.Spec
	if (v.Project != "" && project != v.Project) || (b.Kind != "NODE" || s.Origin == "PROPERTY") && v.Project != project || work["grant_id"] != s.Grant || work["grant_revision"] != b.GrantRevision {
		return empty, grantDenied()
	}
	if !v.Live || v.Occurred < work["created_at"].(int64) || v.Occurred > at || !recentEvent(v.Occurred, at) || at > v.Occurred+s.Age*1000 {
		return empty, reject(409, "事件已过期、非实时或早于订阅修订")
	}
	if v.Trace == "" || v.Depth < 0 || v.Depth >= flowEventDepth {
		return empty, reject(409, "缺少追踪编号或已达到最大传播深度")
	}
	meta, e := b.values(v, at)
	if e != nil {
		return empty, e
	}
	previous, e := q.rows("select event_id,run_id from flow_event_starts where consumer_id=? and trace_id=?", id, v.Trace)
	if e != nil {
		return empty, e
	}
	if len(previous) > 0 {
		if previous[0]["event_id"] == v.ID {
			return eventResult{status: "DELIVERED", reason: "重复投递，沿用已创建的运行", id: field(previous[0], "run_id")}, nil
		}
		return empty, reject(409, "同一因果链已触发本订阅，已阻止回环")
	}
	if s.Cooldown > 0 {
		var last int64
		if e = q.row("select coalesce(max(started_at),0) from flow_event_starts where consumer_id=? and source_kind=? and source_id=?", id, v.Source.Kind, v.Source.ID).Scan(&last); e != nil {
			return empty, e
		}
		if last > 0 && at < last+s.Cooldown*1000 {
			return empty, reject(409, "该资源仍在重入间隔内")
		}
	}
	actor, e := q.triggerOwner(&graphRule{actor: q.user.ID})
	if e != nil {
		return empty, e
	}
	q.user = actor
	fresh, e := q.eventBinding(project, s)
	if e != nil {
		return empty, e
	}
	if e = q.pinEventPublication(project, s.Version); e != nil {
		return empty, e
	}
	scene := ""
	if s.Role != "" {
		binding, err := q.eventScene(project, s, v.Source.ID)
		if err != nil {
			return empty, err
		}
		if binding != b.ScenePlans[v.Source.ID].Scene {
			return empty, reject(409, "来源的场景绑定已变更，请重新预检订阅")
		}
		scene = binding.ID
	}
	in, p, pin, e := q.planEventRule(project, id, revision, fresh, scene, true)
	if e != nil {
		return empty, e
	}
	fresh.Plan = pin
	if scene != "" {
		if pin != b.ScenePlans[v.Source.ID].Plan {
			return empty, reject(409, "该场景的计划或授权已变化，请重新预览")
		}
		fresh.Plan = b.Plan
		fresh.ScenePlans = b.ScenePlans
		meta["sceneId"] = scene
	}
	if selectionHash(fresh) != selectionHash(b) {
		return empty, reject(409, "来源、属性规则修订或执行授权已变化，请重新预览")
	}
	run := uuid.NewString()
	meta["id"], meta["revision"], meta["name"] = id, revision, s.Name
	meta["expiresAt"] = v.Occurred + s.Age*1000
	if s.Property != "" {
		meta["propertyRuleId"], meta["propertyRevision"] = s.Property, b.PropertyRevision
	}
	p.snapshot["trigger"] = meta
	in.key = "event-" + selectionHash([]any{v.ID, id, revision})
	in.hash = selectionHash([]any{in.key, meta, p.digest})
	in.submission = in.key
	if _, e = q.exec(`insert into flow_event_starts(run_id,project_id,entry_id,graph_version,consumer_id,revision,event_id,trace_id,depth,source_kind,source_id,started_at,expires_at)
 values(?,?,?,?,?,?,?,?,?,?,?,?,?)`, run, project, s.Entry, s.Version, id, revision, v.ID, v.Trace, v.Depth, v.Source.Kind, v.Source.ID, at, meta["expiresAt"]); e != nil {
		return empty, e
	}
	if e = q.insertControlRun(in, p, run); e != nil {
		return empty, e
	}
	return eventResult{status: "DELIVERED", reason: "已按订阅修订创建运行", id: run}, nil
}

func (q *request) pinEventPublication(project string, version int64) error {
	query := "select published_version from execution_graphs where project_id=? and published_version=?"
	if q.api.Database.Dialect == "postgres" {
		query += " for share"
	}
	rows, e := q.rows(query, project, version)
	if e != nil {
		return e
	}
	if len(rows) != 1 {
		return reject(409, "入口发布版本已变化，请重新确认规则")
	}
	return nil
}

// Check the independent subscription grant again just before an external
// effect. A queued run cannot outlive the publication, rule or event window.
func (q *request) validEventStart(o *flowActionOrigin) bool {
	if !strings.HasPrefix(o.Rule, "ev-") || !q.api.Plan.Has("events") {
		return false
	}
	rows, e := q.rows(`select c.settings_json,s.source_id from flow_event_starts s
 join resource_event_consumers c on c.id=s.consumer_id and c.revision=s.revision and c.destination='FLOW' and c.enabled=1
 join execution_flow_runs r on r.id=s.run_id and r.trigger_type='RESOURCE_EVENT' and r.created_by=c.user_id and r.project_id=c.project_id and r.deleted_at is null
 join execution_graphs g on g.id=r.graph_id and g.published_version=s.graph_version
 where s.run_id=? and s.consumer_id=? and s.revision=? and s.project_id=? and c.project_id=s.project_id and s.entry_id=? and s.graph_version=? and c.user_id=? and s.expires_at>=?`,
		o.Run, o.Rule, o.RuleVersion, o.Project, o.Entry, o.Version, q.user.ID, now())
	if e != nil || len(rows) != 1 {
		return false
	}
	var old flowEventBinding
	if json.Unmarshal([]byte(field(rows[0], "settings_json")), &old) != nil {
		return false
	}
	active, e := q.eventBinding(o.Project, old.Spec)
	if e != nil {
		return false
	}
	if old.Spec.Role != "" {
		source := field(rows[0], "source_id")
		binding, e := q.eventScene(o.Project, old.Spec, source)
		if e != nil || binding != old.ScenePlans[source].Scene || o.Scene != nil && binding != *o.Scene {
			return false
		}
		active.ScenePlans = old.ScenePlans
	}
	active.Plan = old.Plan
	return selectionHash(active) == selectionHash(old)
}
