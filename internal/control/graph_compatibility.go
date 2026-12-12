package control

import (
	"crypto/hmac"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// Older gateways split a multi-target preview into two HTTP calls. The
// standalone UI and scheduler use the same operations directly in process.
// Keep only the immutable inputs, never a session, request, or open transaction.
type previewTicket struct {
	actor   string
	batch   *nativeGraphBatch
	pending map[string]int
	expires int64
}

func (a *API) splitPreviewRoutes(r chi.Router) {
	var mu sync.Mutex
	tickets := map[string]*previewTicket{}
	const base = graphPrefix + "/flows/{flow}/_preview-targets"
	a.direct(r, "POST", base, 201, operator, func(q *request) (any, error) {
		job, err := q.prepareNativeBatch()
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		at := now()
		for id, p := range tickets {
			if p.expires <= at {
				delete(tickets, id)
			}
		}
		if len(tickets) >= 64 {
			return nil, reject(429, "并发预览已满，请稍后重试")
		}
		id := uuid.NewString()
		pending := map[string]int{}
		for i, v := range job.ids {
			pending[v] = i
		}
		tickets[id] = &previewTicket{actor: q.user.ID, batch: job.native, pending: pending, expires: at + (10 * time.Minute).Milliseconds()}
		return object{"batchId": id, "serverIds": job.ids}, nil
	})
	a.direct(r, "POST", base+"/{batch}/{server}", 201, operator, func(q *request) (any, error) {
		project, err := resourceParam(q, "project")
		if err != nil {
			return nil, err
		}
		id, err := resourceParam(q, "batch")
		if err != nil {
			return nil, err
		}
		server, err := resourceParam(q, "server")
		if err != nil {
			return nil, err
		}
		mu.Lock()
		p := tickets[id]
		if p == nil || p.expires <= now() || p.actor != q.user.ID || p.batch.in.project != project || p.batch.in.flowID != chi.URLParam(q.Request, "flow") {
			mu.Unlock()
			return nil, reject(409, "预览或目标已变化，请重新预览")
		}
		index, ok := p.pending[server]
		delete(p.pending, server)
		if len(p.pending) == 0 {
			delete(tickets, id)
		}
		mu.Unlock()
		if !ok {
			return nil, reject(409, "预览或目标已变化，请重新预览")
		}
		if _, err = q.currentRunPublication(p.batch.in, false); err != nil {
			return nil, err
		}
		return p.batch.preview(q, index)
	})
}

// A forwarded canvas occurrence has precisely the same CAS as the embedded
// scheduler. Never let a forwarded request execute a linear plan or take
// ownership from an active mixed-mode scheduler.
func (q *request) acceptCanvasSlot() (any, error) {
	if q.Header.Get("X-Veyops-Slot") == "" {
		return nil, reject(401, "缺少定时任务凭证")
	}
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	revision, e1 := strconv.ParseInt(chi.URLParam(q.Request, "revision"), 10, 64)
	due, e2 := strconv.ParseInt(chi.URLParam(q.Request, "due"), 10, 64)
	if e1 != nil || e2 != nil || revision < 0 || due < 0 {
		return nil, reject(400, "计划时间或修订无效")
	}
	slot := id + "/" + strconv.FormatInt(revision, 10) + "/" + strconv.FormatInt(due, 10)
	if q.api.SharedGraph != nil || q.api.Vault == nil || q.api.GraphRunner == nil || q.api.GraphRunner.Guard == nil || !hmac.Equal([]byte(q.Header.Get("X-Veyops-Slot")), []byte(q.api.Vault.ScheduleSlot(slot))) {
		return nil, reject(403, "定时任务凭证无效")
	}
	if due > now() {
		return nil, reject(409, "计划尚未到期")
	}
	return q.jobTransaction(func() (any, error) {
		if err := q.api.GraphRunner.Guard(q.Context(), q.tx); err != nil {
			return nil, reject(409, "调度所有权已变化")
		}
		rows, err := q.rows(`select s.id,s.revision,s.next_run_at,v.definition_json from operation_schedules s join operation_plan_versions v on v.plan_id=s.source_id and v.version=s.source_version where s.id=? and s.kind='OPERATION_PLAN' and s.status='ENABLED' and s.revision=? and s.next_run_at=?`, id, revision, due)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			def, err := parseObject(rows[0]["definition_json"])
			if err != nil {
				return nil, err
			}
			if obj(def["canvas"]) != nil {
				if err = q.triggerSchedule(rows[0], now()); err != nil {
					return nil, err
				}
			}
		}
		return object{"accepted": true}, nil
	})
}
