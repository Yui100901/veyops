package control

import (
	"fmt"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func checkScheduling(t *testing.T, q *request, plan, project, host string, preview object, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	const current int64 = 1800000000000
	var owner, service string
	if e := q.row("select created_by from projects where id=?", project).Scan(&owner); e != nil {
		t.Fatal(e)
	}
	if e := q.row("select id from services where project_id=?", project).Scan(&service); e != nil {
		t.Fatal(e)
	}
	fixture := func(hash any) string {
		id := uuid.NewString()
		config := object{"anchorAt": current - 1000, "requireConfirmation": false, "timing": object{"type": "ONCE", "runAt": current}, "target": object{"serverIds": []string{host}}}
		_, e := q.exec("insert into operation_schedules(id,name,owner_id,kind,source_id,source_version,config_json,approved_targets_json,status,next_run_at,created_at,updated_at) values(?,'op',?,'OPERATION_PLAN',?,1,?,?,'ENABLED',?,0,0)", id, owner, plan, encode(config), encode(object{"hash": hash, "ids": []string{host}}), current)
		if e != nil {
			t.Fatal(e)
		}
		return id
	}
	id := fixture(preview["targetHash"])
	stale := fixture("stale")
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if e := q.api.AdvanceOperationSchedules(t.Context(), current); e != nil {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	var n int
	if e := q.row("select count(*) from operation_schedule_runs r join tasks t on t.id=r.task_id where r.schedule_id=? and r.status='QUEUED' and t.created_by=?", id, owner).Scan(&n); e != nil || n != 1 {
		t.Fatal("schedule slot", n, e)
	}
	if e := q.row("select count(*) from operation_schedules where id=? and status='PAUSED' and next_run_at is null", stale).Scan(&n); e != nil || n != 1 {
		t.Fatal("stale target", n, e)
	}
	job := data(call("POST", "services/"+service+"/external-jobs", object{"name": "db check", "cron": "* * * * *", "timeZone": "UTC", "graceMinutes": 0, "subscribe": true}, 201))
	jid := field(job, "id")
	token := field(job, "token")
	due := now()/60000*60000 - 60000
	if _, e := q.exec("update external_jobs set next_due=?,wake_at=? where id=?", due, due, jid); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if e := q.api.AdvanceExternalJobs(t.Context(), due); e != nil {
			t.Fatal(e)
		}
	}
	report := func(key string, body object, status int) object {
		// Exercise the mounted public webhook including middleware and path parameters.
		router := chi.NewRouter()
		q.api.externalJobs(router)
		req := httptest.NewRequest("POST", prefix+"external-jobs/"+jid+"/report", strings.NewReader(encode(body)))
		req.Header.Set("X-Veyops-Job-Token", key)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		if status != 201 {
			return nil
		}
		return data(w)
	}
	body := object{"result": "SUCCESS", "runId": "finished", "plannedAt": due}
	first := report(token, body, 201)
	if first["id"] != report(token, body, 201)["id"] {
		t.Fatal("duplicate receipt")
	}
	report(token, object{"result": "FAILED", "runId": "finished", "plannedAt": due}, 409)
	if e := q.row("select count(*) from operations_notices where event_key like ? and user_id=?", jid+"/"+fmt.Sprint(due)+"/%", owner).Scan(&n); e != nil || n != 2 {
		t.Fatal("alert/recovery", n, e)
	}
	fresh := data(call("POST", "external-jobs/"+jid+"/control", object{"action": "rotate"}, 201))
	report(token, body, 401)
	call("POST", "external-jobs/"+jid+"/control", object{"action": "pause"}, 201)
	report(field(fresh, "token"), object{"result": "SUCCESS", "runId": "new"}, 409)
	checkObservations(t, q, host, project, service, call, data)
}
