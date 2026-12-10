package control

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Yui100901/veyops/internal/schedule"
	"github.com/google/uuid"
)

func (q *request) ensureExternalCycle(j object, due int64) error {
	_, e := q.exec("insert into external_cycles(job_id,due,deadline,state) values(?,?,?,'WAITING') on conflict(job_id,due) do nothing", j["id"], due, due+j["grace"].(int64)*60000)
	return e
}

func (q *request) advanceExternal(j object, at int64) (int64, error) {
	c, e := schedule.Parse(field(j, "cron"), field(j, "zone"))
	if e != nil {
		return 0, e
	}
	next := j["next_due"].(int64)
	for i := 0; next <= at && i < 32; i++ {
		if e = q.ensureExternalCycle(j, next); e != nil {
			return 0, e
		}
		next, e = c.Next(next)
		if e != nil {
			return 0, e
		}
	}
	rows, e := q.rows("select due from external_cycles where job_id=? and state='WAITING' and deadline<=? order by due limit 64", j["id"], at)
	if e != nil {
		return 0, e
	}
	for _, r := range rows {
		due := r["due"].(int64)
		if _, e = q.exec("update external_cycles set state='MISSED',abnormal_at=deadline where job_id=? and due=?", j["id"], due); e != nil {
			return 0, e
		}
		if e = q.externalNotice(j, due, "MISSED", at); e != nil {
			return 0, e
		}
	}
	var wake int64
	if e = q.row("select coalesce(min(deadline),?) from external_cycles where job_id=? and state='WAITING'", next, j["id"]).Scan(&wake); e != nil {
		return 0, e
	}
	_, e = q.exec("update external_jobs set next_due=?,wake_at=? where id=?", next, min(next, wake), j["id"])
	return next, e
}
func (q *request) externalNotice(j object, due int64, kind string, at int64) error {
	rows, e := q.rows("select b.user_id from external_subscriptions b join users u on u.id=b.user_id where b.job_id=? and u.status='ACTIVE'", j["id"])
	if e != nil {
		return e
	}
	suffix, level := "alert", "FAILURE"
	if kind == "RECOVERED" {
		suffix, level = "recovery", "NORMAL"
	}
	zone := field(j, "zone")
	loc, e := time.LoadLocation(zone)
	if e != nil {
		return e
	}
	message := field(j, "name") + " · " + time.UnixMilli(due).In(loc).Format("2006年1月2日 15:04") + " " + zone
	title := "外部作业" + map[string]string{"MISSED": "逾期未报", "FAILED": "执行失败", "RECOVERED": "已恢复"}[kind]
	href := "#/projects/" + field(j, "project_id") + "/services?serviceId=" + field(j, "service_id") + "&panel=external-jobs&job=" + field(j, "id")
	for _, r := range rows {
		_, e = q.exec("insert into operations_notices(id,user_id,project_id,event_key,title,message,href,level,created_at) values(?,?,?,?,?,?,?,?,?) on conflict(event_key,user_id) do nothing", uuid.NewString(), r["user_id"], j["project_id"], fmt.Sprintf("%s/%d/%s", j["id"], due, suffix), title, message, href, level, at)
		if e != nil {
			return e
		}
	}
	return nil
}
func (q *request) applyExternal(j object, due int64, result string, at int64) error {
	rows, e := q.rows("select state,deadline,abnormal_at from external_cycles where job_id=? and due=?", j["id"], due)
	if e != nil {
		return e
	}
	if len(rows) == 0 {
		return errors.New("missing external job cycle")
	}
	r := rows[0]
	switch r["state"] {
	case "SUCCESS", "RECOVERED", "PAUSED":
		return nil
	}
	abnormal := r["abnormal_at"]
	deadline := r["deadline"].(int64)
	if abnormal == nil && at >= deadline {
		abnormal = deadline
		if e = q.externalNotice(j, due, "MISSED", at); e != nil {
			return e
		}
	}
	state := result
	var recovered any
	if result == "FAILED" && abnormal == nil {
		abnormal = at
		if e = q.externalNotice(j, due, "FAILED", at); e != nil {
			return e
		}
	}
	if result == "SUCCESS" && abnormal != nil {
		state = "RECOVERED"
		recovered = at
		if e = q.externalNotice(j, due, state, at); e != nil {
			return e
		}
	}
	_, e = q.exec("update external_cycles set state=?,abnormal_at=?,recovered_at=? where job_id=? and due=?", state, abnormal, recovered, j["id"], due)
	return e
}
func (q *request) externalReceiptSlot(j object, planned any, next, at int64) (any, error) {
	id := j["id"]
	if due, ok := planned.(int64); ok {
		create := due == next
		if due > next && due <= at && due%60000 == 0 {
			c, e := schedule.Parse(field(j, "cron"), field(j, "zone"))
			if e != nil {
				return nil, e
			}
			slot, e := c.Next(due - 1)
			if e != nil {
				return nil, e
			}
			create = slot == due
		}
		if create {
			if e := q.ensureExternalCycle(j, due); e != nil {
				return nil, e
			}
		}
		var eligible bool
		if e := q.row("select exists(select 1 from external_cycles where job_id=? and due=? and state<>'PAUSED')", id, due).Scan(&eligible); e != nil {
			return nil, e
		}
		if eligible {
			return due, nil
		}
		return nil, nil
	}
	if next <= at {
		return nil, nil
	}
	rows, e := q.rows("select state,due,deadline from external_cycles where job_id=? and state in ('WAITING','MISSED','FAILED') order by due desc limit 2", id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 1 && rows[0]["state"] == "WAITING" && rows[0]["due"].(int64) <= at && rows[0]["deadline"].(int64) > at {
		return rows[0]["due"], nil
	}
	if len(rows) == 0 {
		var anyCycles bool
		if e = q.row("select exists(select 1 from external_cycles where job_id=?)", id).Scan(&anyCycles); e != nil {
			return nil, e
		}
		if !anyCycles {
			return next, q.ensureExternalCycle(j, next)
		}
	}
	return nil, nil
}

// AdvanceExternalJobs serializes each bounded catch-up against reports and controls.
func (a *API) AdvanceExternalJobs(ctx context.Context, at int64) error {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	if e != nil {
		return e
	}
	q := &request{Request: req, api: a}
	jobs, e := q.rows("select j.id"+externalFrom+" and j.enabled=1 and j.wake_at<=? order by j.wake_at,j.id limit 32", at)
	if e != nil {
		return e
	}
	var failures []error
	for _, r := range jobs {
		_, e = q.jobTransaction(func() (any, error) {
			j, e := q.externalJob(field(r, "id"), true)
			var p *problem
			if errors.As(e, &p) && p.status == 404 {
				return nil, nil
			}
			if e != nil {
				return nil, e
			}
			if j["enabled"] != int64(1) || j["wake_at"].(int64) > at {
				return nil, nil
			}
			return q.advanceExternal(j, at)
		})
		if e != nil {
			failures = append(failures, fmt.Errorf("external job %v: %w", r["id"], e))
		}
	}
	return errors.Join(failures...)
}
