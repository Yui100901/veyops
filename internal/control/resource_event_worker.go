package control

import (
	"context"
	"errors"
	"net/url"
	"slices"

	"github.com/google/uuid"
)

type eventResult struct{ status, reason, id string }
type eventSink func(*request, resourceEvent, object, int64) (eventResult, error)

func applyEvent(q *request, v resourceEvent, work object, at int64) (eventResult, error) {
	if work["destination"] == "FLOW" {
		return q.dispatchEventFlow(v, work, at)
	}
	denied := eventResult{status: "SUPPRESSED", reason: "授权已失效"}
	g, err := q.grantFor(field(work, "project_id"), field(work, "grant_id"), field(work, "user_id"), "SUBSCRIBE")
	if err != nil {
		var p *problem
		if errors.As(err, &p) {
			return denied, nil
		}
		return eventResult{}, err
	}
	if g.Revision != work["grant_revision"] || g.Capability != v.Capability || !slices.Contains(g.Targets, v.Source.ID) || (v.Project != "" && v.Project != g.Project) {
		return denied, nil
	}
	switch work["destination"] {
	case "INBOX":
		return eventResult{status: "DELIVERED", id: v.ID}, nil
	case "NOTICE":
		if !q.api.Plan.Has("notifications") || !v.Live || !recentEvent(v.Occurred, at) {
			return eventResult{status: "SUPPRESSED", reason: "通知已关闭或事件已过期"}, nil
		}
		user, _, e := q.grantActor(g.Project, g.Subject)
		if e != nil || user.Restricted {
			return denied, nil
		}
		level := "NORMAL"
		if v.Level == "ERROR" {
			level = "FAILURE"
		} else if v.Level == "WARNING" {
			level = "WARNING"
		}
		// Do not copy sensor values, arbitrary strings or log content to the
		// longer-lived notification inbox. A reader must open the source again.
		var id string
		e = q.row(`insert into operations_notices(id,user_id,project_id,event_key,title,message,href,level,created_at)
     values(?,?,?,?,'订阅事件','已收到新的节点事件，请查看节点时间线。',?,?,?)
     on conflict(event_key,user_id) do update set event_key=excluded.event_key returning id`, uuid.NewString(), g.Subject, g.Project, "resource-event/"+v.ID, "#/nodes?nodeId="+url.QueryEscape(v.Source.ID), level, at).Scan(&id)
		return eventResult{status: "DELIVERED", id: id}, e
	}
	return eventResult{status: "SUPPRESSED", reason: "未启用此订阅方式"}, nil
}

func (q *request) processEvent(id, consumer string, revision int64, at int64, sink eventSink) error {
	statement := `select c.*,d.attempts from resource_event_deliveries d join resource_event_consumers c on d.consumer_id=c.id
 where d.event_id=? and d.consumer_id=? and d.revision=? and d.status in ('PENDING','RETRY') and d.due_at<=?`
	if q.api.Database.Dialect == "postgres" {
		statement += " for update of d,c skip locked"
	}
	rows, e := q.rows(statement, id, consumer, revision, at)
	if e != nil || len(rows) == 0 {
		return e
	}
	work := rows[0]
	attempt := work["attempts"].(int64) + 1
	result := eventResult{status: "SUPPRESSED", reason: "订阅已停用或版本已变更"}
	if work["enabled"] == int64(1) && work["revision"] == revision {
		events, err := q.rows("select * from resource_events where id=?", id)
		if err != nil || len(events) == 0 {
			return err
		}
		v, err := eventFromRow(events[0])
		if err != nil {
			return err
		}
		if _, err = q.exec("savepoint event_delivery"); err != nil {
			return err
		}
		result, err = sink(q, v, work, at)
		if err != nil {
			if _, e = q.exec("rollback to savepoint event_delivery"); e != nil {
				return e
			}
			result = eventResult{status: "RETRY", reason: "处理失败，等待重试"}
			if attempt >= 5 {
				result = eventResult{status: "FAILED", reason: "连续五次处理失败"}
			}
		}
		if _, err = q.exec("release savepoint event_delivery"); err != nil {
			return err
		}
	}
	due := at
	if result.status == "RETRY" {
		due += 1000 << min(attempt, 6)
	}
	_, e = q.exec(`update resource_event_deliveries set status=?,attempts=?,updated_at=?,due_at=?,reason=?,result_id=?
 where event_id=? and consumer_id=? and revision=?`, result.status, attempt, at, due, result.reason, result.id, id, consumer, revision)
	return e
}
func (a *API) EventSweep(owner failureOwner) func(context.Context, int64) error {
	return a.eventSweep(owner, applyEvent)
}
func (a *API) eventSweep(owner failureOwner, sink eventSink) func(context.Context, int64) error {
	return func(ctx context.Context, at int64) error {
		if !a.Plan.Has("events") {
			return nil
		}
		q := a.recoveryRequest(ctx)
		use := func(fn func() error) error {
			_, e := q.jobTransaction(func() (any, error) {
				if e := owner(ctx, q.tx); e != nil {
					return nil, e
				}
				return nil, fn()
			})
			return e
		}
		// The graph bridge is optional. An unavailable source must not block
		// independent device subscribers from draining their own queues.
		var failures []error
		for _, bridge := range []func(int64) error{q.advancePresence, q.bridgeRunEvents} {
			if e := use(func() error { return bridge(at) }); e != nil {
				failures = append(failures, e)
			}
		}
		rows, e := q.rows(`select event_id,consumer_id,revision from resource_event_deliveries where status in ('PENDING','RETRY') and due_at<=?
 order by due_at,event_id,consumer_id limit 100`, at)
		if e != nil {
			return e
		}
		for _, r := range rows {
			if e = use(func() error {
				return q.processEvent(field(r, "event_id"), field(r, "consumer_id"), r["revision"].(int64), at, sink)
			}); e != nil {
				failures = append(failures, e)
			}
		}
		if e = use(func() error {
			if _, err := q.exec(`delete from flow_event_starts where run_id in (select s.run_id from flow_event_starts s where s.started_at<? and not exists(select 1 from execution_flow_runs r where r.id=s.run_id) order by s.started_at,s.run_id limit 1000)`, at-eventRetention); err != nil {
				return err
			}
			_, err := q.exec(`delete from resource_events where id in (select id from resource_events where received_at<? order by received_at,id limit 1000)`, at-eventRetention)
			return err
		}); e != nil {
			failures = append(failures, e)
		}
		return errors.Join(failures...)
	}
}
