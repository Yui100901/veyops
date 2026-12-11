package control

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/schedule"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const externalFrom = " from external_jobs j join services s on s.id=j.service_id join projects p on p.id=s.project_id where s.archived_at is null and p.deleted_at is null"

var jobToken = regexp.MustCompile("^[A-Za-z0-9_-]{43}$")

func newJobToken() (string, string, error) {
	var bytes [32]byte
	if _, e := rand.Read(bytes[:]); e != nil {
		return "", "", e
	}
	token := base64.RawURLEncoding.EncodeToString(bytes[:])
	return token, digestJobToken(token), nil
}
func digestJobToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}
func checkJobToken(digest, token string) error {
	if !jobToken.MatchString(token) || subtle.ConstantTimeCompare([]byte(digest), []byte(digestJobToken(token))) != 1 {
		return reject(401, "回执凭据无效")
	}
	return nil
}
func (q *request) externalJob(id string, lock bool) (object, error) {
	if lock {
		if _, e := q.exec("update external_jobs set enabled=enabled where id=?", id); e != nil {
			return nil, e
		}
	}
	rows, e := q.rows("select j.*,s.project_id"+externalFrom+" and j.id=?", id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "作业不存在")
	}
	return rows[0], nil
}
func externalCalendar(o object) (*schedule.Calendar, error) {
	c, e := schedule.Parse(field(o, "cron"), field(o, "timeZone"))
	if e != nil {
		return nil, reject(400, e.Error())
	}
	return c, nil
}
func (a *API) externalJobs(r chi.Router) {
	a.route(r, "POST", "external-jobs/preview", 201, operator, func(q *request) (any, error) {
		o, e := q.body("cron", "timeZone")
		if e != nil {
			return nil, e
		}
		c, e := externalCalendar(o)
		if e != nil {
			return nil, e
		}
		at := now()
		slots := make([]int64, 3)
		for i := range slots {
			at, e = c.Next(at)
			if e != nil {
				return nil, reject(400, e.Error())
			}
			slots[i] = at
		}
		return slots, nil
	})
	a.route(r, "POST", "services/{id}/external-jobs", 201, operator, func(q *request) (any, error) {
		o, e := q.body("name", "cron", "timeZone", "graceMinutes", "subscribe")
		if e != nil {
			return nil, e
		}
		name := strings.TrimSpace(field(o, "name"))
		subscribe, ok := o["subscribe"].(bool)
		if !validText(name, 1, 120) || !ok || !inRange(o["graceMinutes"], 0, 10080, true) {
			return nil, reject(400, "作业名称或配置无效")
		}
		c, e := externalCalendar(o)
		if e != nil {
			return nil, e
		}
		due, e := c.Next(now())
		if e != nil {
			return nil, reject(400, e.Error())
		}
		service := chi.URLParam(q.Request, "id")
		var active bool
		if e = q.row("select exists(select 1 from services s join projects p on p.id=s.project_id where s.id=? and s.archived_at is null and p.deleted_at is null)", service).Scan(&active); e != nil {
			return nil, e
		}
		if !active {
			return nil, reject(404, "服务不可用")
		}
		id := uuid.NewString()
		token, digest, e := newJobToken()
		if e != nil {
			return nil, e
		}
		_, e = q.exec("insert into external_jobs(id,name,cron,zone,service_id,grace,enabled,next_due,wake_at,digest) values(?,?,?,?,?,?,1,?,?,?)", id, name, o["cron"], o["timeZone"], service, int64(o["graceMinutes"].(float64)), due, due, digest)
		if e == nil && subscribe {
			_, e = q.exec("insert into external_subscriptions(job_id,user_id) values(?,?)", id, q.user.ID)
		}
		return object{"id": id, "token": token}, e
	})
	a.route(r, "GET", "projects/{id}/external-jobs", 200, signed, func(q *request) (any, error) {
		return q.rows(`select j.id,j.name,j.service_id as "serviceId",j.cron,j.zone,j.grace,j.enabled,j.next_due as "nextDue",j.last_received as "lastReceived",j.last_success as "lastSuccess",exists(select 1 from external_subscriptions b where b.job_id=j.id and b.user_id=?) as subscribed,(j.digest is not null) as "hasToken",(select c.state from external_cycles c where c.job_id=j.id order by c.due desc limit 1) as status,(select min(c.deadline) from external_cycles c where c.job_id=j.id and c.state='WAITING') as "pendingDeadline"`+externalFrom+" and p.id=? order by j.name,j.id", q.user.ID, chi.URLParam(q.Request, "id"))
	})
	a.route(r, "GET", "external-jobs/{id}/history", 200, signed, func(q *request) (any, error) {
		id := chi.URLParam(q.Request, "id")
		if _, e := q.externalJob(id, false); e != nil {
			return nil, e
		}
		cycles, e := q.rows("select * from external_cycles where job_id=? order by due desc limit 50", id)
		if e != nil {
			return nil, e
		}
		receipts, e := q.rows("select id,run_key,planned,due,result,summary,received from external_receipts where job_id=? order by received desc,id desc limit 50", id)
		return object{"cycles": cycles, "receipts": receipts}, e
	})
	a.route(r, "POST", "external-jobs/{id}/subscription", 201, signed, func(q *request) (any, error) {
		o, e := q.body("enabled")
		if e != nil {
			return nil, e
		}
		v, ok := o["enabled"].(bool)
		if !ok {
			return nil, reject(400, "订阅状态无效")
		}
		id := chi.URLParam(q.Request, "id")
		if _, e = q.externalJob(id, true); e != nil {
			return nil, e
		}
		if v {
			_, e = q.exec("insert into external_subscriptions(job_id,user_id) values(?,?) on conflict(job_id,user_id) do nothing", id, q.user.ID)
		} else {
			_, e = q.exec("delete from external_subscriptions where job_id=? and user_id=?", id, q.user.ID)
		}
		return object{"ok": true}, e
	})
	a.route(r, "POST", "external-jobs/{id}/control", 201, operator, func(q *request) (any, error) {
		o, e := q.body("action")
		if e != nil {
			return nil, e
		}
		id := chi.URLParam(q.Request, "id")
		j, e := q.externalJob(id, true)
		if e != nil {
			return nil, e
		}
		switch field(o, "action") {
		case "pause":
			_, e = q.exec("update external_jobs set enabled=0 where id=?", id)
			if e == nil {
				_, e = q.exec("update external_cycles set state='PAUSED' where job_id=? and state='WAITING'", id)
			}
		case "resume":
			if j["enabled"] == int64(0) {
				c, e := schedule.Parse(field(j, "cron"), field(j, "zone"))
				if e != nil {
					return nil, e
				}
				next, e := c.Next(now())
				if e != nil {
					return nil, e
				}
				if _, e = q.exec("update external_cycles set state='WAITING' where job_id=? and due=? and state='PAUSED'", id, next); e != nil {
					return nil, e
				}
				if _, e = q.exec("update external_jobs set enabled=1,next_due=?,wake_at=? where id=?", next, next, id); e != nil {
					return nil, e
				}
			}
		case "revoke":
			_, e = q.exec("update external_jobs set digest=null where id=?", id)
		case "rotate":
			token, digest, e := newJobToken()
			if e != nil {
				return nil, e
			}
			_, e = q.exec("update external_jobs set digest=? where id=?", digest, id)
			return object{"token": token}, e
		default:
			return nil, reject(400, "作业操作无效")
		}
		return object{"ok": true}, e
	})
	a.route(r, "POST", "external-jobs/{id}/receipts/{receipt}/assign", 201, operator, assignExternal)
	a.direct(r, "POST", "external-jobs/{id}/report", 201, public, receiveExternal)
}

func (q *request) jobTransaction(f func() (any, error)) (any, error) {
	tx, e := q.api.Database.BeginTx(q.Context(), nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	q.tx = tx
	defer func() {
		q.tx = nil
		q.enqueuedTask = false
	}()
	v, e := f()
	if e != nil {
		return nil, e
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if q.enqueuedTask && q.api.WakeWorker != nil {
		q.api.WakeWorker()
	}
	return v, nil
}
func receiveExternal(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	token := q.Header.Get("X-Veyops-Job-Token")
	if !jobToken.MatchString(token) {
		return nil, reject(401, "回执凭据无效")
	}
	var digest sql.NullString
	e := q.row("select j.digest"+externalFrom+" and j.id=?", id).Scan(&digest)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return nil, e
	}
	if e = checkJobToken(digest.String, token); e != nil {
		return nil, e
	}
	o, e := q.body("result", "runId", "plannedAt", "summary")
	if e != nil {
		return nil, e
	}
	result := field(o, "result")
	run := field(o, "runId")
	summary := field(o, "summary")
	if result != "SUCCESS" && result != "FAILED" || o["runId"] != nil && (!validText(run, 1, 128) || strings.TrimSpace(run) == "") || o["summary"] != nil && (!validText(summary, 0, 500) || o["summary"] != summary) {
		return nil, reject(400, "回执无效")
	}
	var planned any
	if o["plannedAt"] != nil {
		slot, ok := epochMillis(o["plannedAt"])
		if !ok {
			return nil, reject(400, "计划时间无效")
		}
		planned = slot
	}
	return q.jobTransaction(func() (any, error) {
		j, e := q.externalJob(id, true)
		if e != nil {
			return nil, e
		}
		if e = checkJobToken(field(j, "digest"), token); e != nil {
			return nil, e
		}
		if run != "" {
			rows, e := q.rows("select id,result,planned,due from external_receipts where job_id=? and run_key=?", id, run)
			if e != nil {
				return nil, e
			}
			if len(rows) > 0 {
				r := rows[0]
				if r["result"] != result || r["planned"] != planned {
					return nil, reject(409, "同一运行标识已有不同回执")
				}
				return object{"id": r["id"], "plannedAt": r["due"]}, nil
			}
		}
		if j["enabled"] != int64(1) {
			return nil, reject(409, "作业已暂停")
		}
		at := now()
		next, e := q.advanceExternal(j, at)
		if e != nil {
			return nil, e
		}
		due, e := q.externalReceiptSlot(j, planned, next, at)
		if e != nil {
			return nil, e
		}
		receipt := uuid.NewString()
		if _, e = q.exec("insert into external_receipts(id,job_id,run_key,planned,due,result,summary,received) values(?,?,?,?,?,?,?,?)", receipt, id, nullText(run), planned, due, result, summary, at); e != nil {
			return nil, e
		}
		if slot, ok := due.(int64); ok {
			if e = q.applyExternal(j, slot, result, at); e != nil {
				return nil, e
			}
		}
		_, e = q.exec("update external_jobs set last_received=?,last_success=case when ?='SUCCESS' then ? else last_success end where id=?", at, result, at, id)
		return object{"id": receipt, "plannedAt": due}, e
	})
}
func assignExternal(q *request) (any, error) {
	o, e := q.body("plannedAt")
	if e != nil {
		return nil, e
	}
	due, okTime := epochMillis(o["plannedAt"])
	if !okTime {
		return nil, reject(400, "计划时间无效")
	}
	id, rid := chi.URLParam(q.Request, "id"), chi.URLParam(q.Request, "receipt")
	j, e := q.externalJob(id, true)
	if e != nil {
		return nil, e
	}
	rows, e := q.rows("select planned,due,result from external_receipts where job_id=? and id=?", id, rid)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "回执不存在")
	}
	r := rows[0]
	if r["due"] == due {
		return object{"ok": true}, nil
	}
	if r["due"] != nil || j["enabled"] != int64(1) || r["planned"] != nil && r["planned"] != due {
		return nil, reject(409, "此回执不能归入该周期")
	}
	var ok bool
	if e = q.row("select exists(select 1 from external_cycles where job_id=? and due=? and state<>'PAUSED')", id, due).Scan(&ok); e != nil {
		return nil, e
	}
	if !ok {
		return nil, reject(400, "请选择作业的有效周期")
	}
	if _, e = q.exec("update external_receipts set due=? where id=?", due, rid); e != nil {
		return nil, e
	}
	return object{"ok": true}, q.applyExternal(j, due, field(r, "result"), now())
}
