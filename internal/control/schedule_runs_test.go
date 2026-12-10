package control

import (
	"encoding/json"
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
	current := now()
	var owner, service string
	if e := q.row("select created_by from projects where id=?", project).Scan(&owner); e != nil {
		t.Fatal(e)
	}
	if e := q.row("select id from services where project_id=?", project).Scan(&service); e != nil {
		t.Fatal(e)
	}
	base := "operation-schedules"
	input := object{"name": "lifecycle", "kind": "OPERATION_PLAN", "sourceId": plan, "sourceVersion": 1, "timing": object{"type": "INTERVAL", "timeZone": "Asia/Shanghai", "intervalSeconds": 120}, "target": object{"serverIds": []string{host}}}
	proposal := data(call("POST", base+"/preview", input, 201))
	input["enabled"] = false
	input["expectedConfigurationHash"] = proposal["configurationHash"]
	card := data(call("POST", base, input, 201))
	pathToCard := base + "/" + field(card, "id")
	delete(input, "enabled")
	delete(input, "expectedConfigurationHash")
	hash := data(call("POST", pathToCard+"/preview", input, 201))["configurationHash"]
	check := object{"expectedConfigurationHash": hash}
	enabled := data(call("POST", pathToCard+"/enable", check, 201))
	if enabled["status"] != "ENABLED" || enabled["nextRunAt"] == nil {
		t.Fatal(enabled)
	}
	call("POST", pathToCard+"/enable", check, 409)
	call("DELETE", pathToCard, nil, 200)
	fixture := func(hash any, confirm bool, due int64) string {
		id := uuid.NewString()
		config := object{"anchorAt": due - 1000, "requireConfirmation": confirm, "timing": object{"type": "ONCE", "runAt": due}, "target": object{"serverIds": []string{host}}}
		_, e := q.exec("insert into operation_schedules(id,name,owner_id,kind,source_id,source_version,config_json,approved_targets_json,status,next_run_at,created_at,updated_at) values(?,'op',?,'OPERATION_PLAN',?,1,?,?,'ENABLED',?,0,0)", id, owner, plan, encode(config), encode(object{"hash": hash, "ids": []string{host}}), due)
		if e != nil {
			t.Fatal(e)
		}
		return id
	}
	id := fixture(preview["targetHash"], false, current)
	stale := fixture("stale", false, current)
	pending := fixture(preview["targetHash"], true, current)
	approve := fixture(preview["targetHash"], true, current)
	drift := fixture(preview["targetHash"], true, current)
	otherOwner := data(call("POST", "users", object{"username": "scheduled-operator", "role": "OPERATOR", "password": "schedule-fixture-1234"}, 201))
	if _, e := q.exec("update operation_schedules set owner_id=? where id=?", otherOwner["id"], approve); e != nil {
		t.Fatal(e)
	}
	missed := fixture(preview["targetHash"], false, current-60000)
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
	if e := q.row("select count(*) from operation_schedule_runs where schedule_id=? and status='SKIPPED' and missed_until=? and task_id is null", missed, current).Scan(&n); e != nil || n != 1 {
		t.Fatal("missed run", n, e)
	}
	expires := current + 15*60000
	if e := q.row("select count(*) from operation_schedule_runs where schedule_id=? and status='AWAITING_CONFIRMATION' and confirmation_expires_at=? and task_id is null", pending, expires).Scan(&n); e != nil || n != 1 {
		t.Fatal("approval required", n, e)
	}
	approvePath := func(id string) string {
		var run string
		if e := q.row("select id from operation_schedule_runs where schedule_id=?", id).Scan(&run); e != nil {
			t.Fatal(e)
		}
		return "operation-schedules/" + id + "/runs/" + run + "/approve"
	}
	target := approvePath(approve)
	call("POST", target, object{"confirmed": false}, 400)
	answers := make(chan int, 2)
	for range 2 {
		go func() { answers <- call("POST", target, object{"confirmed": true}, 0).Code }()
	}
	firstCode, secondCode := <-answers, <-answers
	if !(firstCode == 201 && secondCode == 409 || firstCode == 409 && secondCode == 201) {
		t.Fatal("duplicate approval", firstCode, secondCode)
	}
	if e := q.row("select count(*) from operation_schedule_runs r join tasks t on t.id=r.task_id join audit_logs a on a.resource_id=r.schedule_id where r.schedule_id=? and r.status='QUEUED' and a.action='schedule.approve' and a.user_id=? and t.created_by=?", approve, owner, otherOwner["id"]).Scan(&n); e != nil || n != 1 {
		t.Fatal("task owner or approver audit", n, e)
	}
	if _, e := q.exec("update operation_schedules set approved_targets_json=? where id=?", encode(object{"hash": "changed", "ids": []string{host}}), drift); e != nil {
		t.Fatal(e)
	}
	call("POST", approvePath(drift), object{"confirmed": true}, 409)
	if e := q.row("select count(*) from operation_schedules s join operation_schedule_runs r on r.schedule_id=s.id join audit_logs a on a.resource_id=s.id where s.id=? and s.status='PAUSED' and s.next_run_at is null and r.status='FAILED' and r.task_id is null and r.reason=s.status_reason and a.action='schedule.approval-paused'", drift).Scan(&n); e != nil || n != 1 {
		t.Fatal("approval failure must commit pause and audit", n, e)
	}
	if e := q.api.AdvanceOperationSchedules(t.Context(), expires); e != nil {
		t.Fatal(e)
	}
	if e := q.row("select count(*) from operation_schedule_runs where schedule_id=? and status='SKIPPED' and task_id is null", pending).Scan(&n); e != nil || n != 1 {
		t.Fatal("expired approval", n, e)
	}
	call("POST", approvePath(pending), object{"confirmed": true}, 409)
	list := func(path string) []object {
		t.Helper()
		var response struct{ Data []object }
		if e := json.Unmarshal(call("GET", path, nil, 200).Body.Bytes(), &response); e != nil {
			t.Fatal(e)
		}
		return response.Data
	}
	if schedules := list("operation-schedules"); len(schedules) < 4 {
		t.Fatal("missing schedule cards", schedules)
	}
	path := "operation-schedules/" + pending
	if shown := data(call("POST", path+"/disable", nil, 201)); shown["status"] != "DISABLED" || obj(shown["lastRun"])["status"] != "SKIPPED" {
		t.Fatal(shown)
	}
	call("DELETE", path, nil, 200)
	history := list(path + "/runs")
	if len(history) != 1 || history[0]["scheduleId"] != pending || history[0]["reason"] != "等待人工确认超时" {
		t.Fatal(history)
	}
	for _, s := range list("operation-schedules") {
		if s["id"] == pending {
			t.Fatal("deleted schedule visible")
		}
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
	checkProtectionSchedule(t, q, project, service, host, owner)
}
