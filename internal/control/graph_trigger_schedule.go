package control

import (
	"context"
	"errors"
	"strconv"
	"sync"

	"github.com/Yui100901/veyops/internal/flowruntime"
	"github.com/Yui100901/veyops/internal/schedule"
)

// Each schedule is checked in a separate transaction. Refreshing the worker
// lease, advancing next_at and registering runs are one durable operation.
// Scan upstream rules with a cursor so a busy project cannot starve later ones.
func (a *API) GraphTriggerSweep() func(context.Context, int64) error {
	var mu sync.Mutex
	cursor := ""
	return func(ctx context.Context, at int64) error {
		if !a.Plan.Has("flows") {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		q := a.recoveryRequest(ctx)
		cron, err := q.rows("select id,project_id from "+activeGraphRules+" and kind='CRON' and next_at<=? and ("+a.approvedTriggerSQL()+") order by next_at,id limit 50", at)
		if err != nil {
			return err
		}
		upstream, err := q.rows("select id,project_id from "+activeGraphRules+" and kind='UPSTREAM' and id>? and ("+a.approvedTriggerSQL()+") order by id limit 50", cursor)
		if err != nil {
			return err
		}
		cursor = ""
		if len(upstream) == 50 {
			cursor = field(upstream[49], "id")
		}
		var first error
		for _, row := range append(cron, upstream...) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			id, project := field(row, "id"), field(row, "project_id")
			if err := q.scheduledRule(id, project, at); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
}

func (q *request) scheduledRule(id, project string, at int64) error {
	before, err := q.loadRule(id)
	if err != nil {
		return err
	}
	if before.project != project || !before.enabled || !approvedTrigger(before.cfg) {
		return nil
	}
	var prepared *triggerPreparation
	var cronMeta object
	switch before.kind {
	case "CRON":
		if !before.due.Valid || before.due.Int64 > at {
			return nil
		}
		cronMeta = object{"eventSource": "CRON", "scheduledAt": before.due.Int64}
		if before.cfg["cronMode"] == "POLL" {
			cronMeta["eventSource"] = "POLL"
			cronMeta["checkedAt"] = at
		}
		prepared, err = q.prepareDelivery(before, cronMeta, false, providerDelivery{})
	case "UPSTREAM":
		candidates, e := q.upstreamTriggers(before)
		if e != nil {
			return e
		}
		if len(candidates) > 0 {
			prepared, err = q.prepareDelivery(before, object{}, false, providerDelivery{})
		}
	default:
		return nil
	}
	if err != nil {
		return err
	}
	var created []string
	_, err = q.jobTransaction(func() (any, error) {
		if err := q.lockRunProject(project); err != nil {
			return nil, err
		}
		r, err := q.loadRule(id)
		if err != nil {
			return nil, err
		}
		if !sameTrigger(before, r) || r.due != before.due {
			return nil, nil
		}
		if _, err = q.triggerOwner(r); err != nil {
			var p *problem
			if !errors.As(err, &p) {
				return nil, err
			}
			_, err = q.exec("update execution_graph_triggers set enabled=0,source_error=?,next_at=null,updated_at=? where id=?", p.message, at, id)
			if err != nil {
				return nil, err
			}
			q.user.ID = r.actor
			return nil, q.audit("execution-graph.trigger.pause", "execution-graph-trigger", id, object{"reason": "OWNER_REVOKED"})
		}
		r.prepared = prepared
		deliver := func(key string, meta object) error {
			_, runs, err := q.dispatchEvent(r, key, meta, false)
			created = append(created, runs...)
			return err
		}
		if r.kind == "CRON" {
			if !r.due.Valid || r.due.Int64 > at {
				return nil, nil
			}
			next, err := (schedule.Timing{Type: "CRON", Cron: field(r.cfg, "cron"), TimeZone: field(r.cfg, "timeZone")}).Next(at, at)
			if err != nil {
				return nil, err
			}
			key := "cron-" + strconv.FormatInt(r.due.Int64, 10)
			if r.cfg["cronMode"] == "POLL" {
				key = "poll:" + strconv.FormatInt(r.due.Int64, 10)
				out, runs, e := q.dispatchEvent(r, key, cronMeta, false)
				if e != nil {
					return nil, e
				}
				created = append(created, runs...)
				var failure any
				if out["status"] == "REJECTED" {
					failure = out["error"]
				}
				_, err = q.exec("update execution_graph_triggers set next_at=?,source_checked_at=?,source_error=? where id=?", next, at, failure, id)
				return nil, err
			}
			if _, err = q.exec("update execution_graph_triggers set next_at=? where id=?", next, id); err != nil {
				return nil, err
			}
			return nil, deliver(key, cronMeta)
		}
		if prepared == nil {
			return nil, nil
		}
		rows, err := q.upstreamTriggers(r)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if err = deliver(field(row, "id"), object{"eventSource": "UPSTREAM", "upstreamRunId": row["id"], "upstreamStatus": row["status"], "upstreamVersion": row["version"]}); err != nil {
				return nil, err
			}
			if len(created) >= 100 {
				break
			}
		}
		return nil, nil
	})
	if err == nil {
		q.advanceBatch(created)
	}
	return err
}

func (q *request) upstreamTriggers(r *graphRule) ([]object, error) {
	since := r.updated
	if v, ok := r.cfg["enabledSince"].(float64); ok && v > 0 {
		since = int64(v)
	}
	return q.rows(flowruntime.UpstreamCandidates("sqlite", field(r.cfg, "upstreamStatus")), r.project, r.cfg["upstreamFlowId"], since, r.id)
}
