package control

import (
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func checkIncidentClaims(t *testing.T, q *request, loc string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	at := now()
	id := uuid.NewString()
	add := func(id, kind, status string, at int64) {
		t.Helper()
		if _, e := q.exec("insert into service_monitor_events(id,location_id,kind,status,level,message,created_at) values(?,?,?,?,'WARNING','fixture',?)", id, loc, kind, status, at); e != nil {
			t.Fatal(e)
		}
	}
	add(id, "EXITED", "EXITED", at)
	context := data(call("GET", "service-monitor-events/"+id+"/context", nil, 200))
	monitor := field(context, "monitorId")
	history := data(call("GET", "service-monitors/"+monitor+"/events?eventId="+id, nil, 200))
	if len(items(history["items"])) != 1 || context["locationId"] != loc {
		t.Fatal(context, history)
	}
	call("GET", "service-monitors/"+monitor+"/events?cursor=invalid", nil, 400)
	checkChangeTimeline(t, q, id, loc, at, call, data)
	path := "service-monitor-events/" + id + "/collaboration"
	router := chi.NewRouter()
	q.api.incidentCases(router)
	type member struct {
		id     string
		cookie *http.Cookie
	}
	members := []member{}
	for _, name := range []string{"incident-one", "incident-two"} {
		password := "operator-fixture-1234"
		u := data(call("POST", "users", object{"username": name, "password": password, "role": "OPERATOR"}, 201))
		c := call("POST", "auth/login", object{"username": name, "password": password}, 201).Result().Cookies()[0]
		if _, e := q.exec("update users set must_change_password=0 where id=?", u["id"]); e != nil {
			t.Fatal(e)
		}
		members = append(members, member{field(u, "id"), c})
	}
	var wg sync.WaitGroup
	codes := [2]int{}
	for i, m := range members {
		wg.Go(func() {
			req := httptest.NewRequest("POST", prefix+path, strings.NewReader(`{"action":"CLAIM","revision":0}`))
			req.AddCookie(m.cookie)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			codes[i] = w.Code
		})
	}
	wg.Wait()
	loser := 0
	if codes[0] == 201 {
		loser = 1
	}
	if codes[loser] != 409 || codes[1-loser] != 201 {
		t.Fatal("concurrent claim", codes)
	}
	call("POST", path, object{"action": "REVIEW", "revision": 1}, 409)
	changed := data(call("POST", path, object{"action": "TRANSFER", "revision": 1, "owner": members[loser].id, "note": "下一班接手"}, 201))
	if changed["revision"] != float64(2) || len(items(changed["history"])) != 2 {
		t.Fatal(changed)
	}
	add(uuid.NewString(), "RECOVERED", "RUNNING", at+1)
	review := data(call("POST", path, object{"action": "REVIEW", "revision": 2}, 201))
	if review["state"] != "已复核" {
		t.Fatal(review)
	}
}
