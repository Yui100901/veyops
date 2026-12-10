package control

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func checkChangeTimeline(t *testing.T, q *request, event, location string, at int64, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	var server, actor string
	if e := q.row("select l.server_id,p.created_by from service_log_sources l join projects p on p.id=l.project_id where l.id=?", location).Scan(&server, &actor); e != nil {
		t.Fatal(e)
	}
	const unit = "nginx.service"
	if _, e := q.exec("update service_monitor_events set instances_json=? where id=?", encode([]object{{"id": unit}}), event); e != nil {
		t.Fatal(e)
	}
	for i := range 27 {
		instance := unit
		if i == 26 {
			instance = "other.service"
		}
		op := uuid.NewString()
		if _, e := q.exec("insert into runtime_operations(id,server_id,actor_id,type,instance_id,name,action,status,created_at) values(?,?,?,'SYSTEMD',?,?,'RESTART','SUCCEEDED',?)", op, server, actor, instance, instance, at-1); e != nil {
			t.Fatal(e)
		}
		if _, e := q.exec("insert into audit_logs(id,actor_type,user_id,action,resource_type,resource_id,details_json,created_at) values(?,'USER',?,'runtime_service.restart','server',?,?,?)", uuid.NewString(), actor, server, encode(object{"operationId": op}), at); e != nil {
			t.Fatal(e)
		}
	}
	path := "service-monitor-events/" + event + "/changes"
	page := data(call("GET", path, nil, 200))
	first := items(page["items"])
	cursor := field(page, "nextCursor")
	if len(first) != 25 || cursor == "" {
		t.Fatal("missing timeline page", len(first), cursor)
	}
	seen := map[string]bool{}
	for _, v := range first {
		r := obj(v)
		if r["relation"] != "INSTANCE" || len(items(r["evidence"])) != 1 {
			t.Fatal(r)
		}
		seen[field(r, "key")] = true
	}
	second := data(call("GET", path+"?cursor="+cursor, nil, 200))
	entries := items(second["items"])
	if len(entries) != 1 || seen[field(obj(entries[0]), "key")] || second["nextCursor"] != nil {
		t.Fatal(second)
	}
	hostPage := data(call("GET", path+"?scope=host", nil, 200))
	if hostPage["nextCursor"] == nil {
		t.Fatal("missing host page")
	}
	call("GET", path+"?minutes=17", nil, 400)
	call("GET", path+"?cursor=broken", nil, 400)
	call("GET", "service-monitor-events/"+uuid.NewString()+"/changes", nil, 404)
	viewer := data(call("POST", "users", object{"username": "timeline-viewer", "password": "timeline-fixture-123", "role": "VIEWER"}, 201))
	if _, e := q.exec("update users set must_change_password=0 where id=?", viewer["id"]); e != nil {
		t.Fatal(e)
	}
	cookie := call("POST", "auth/login", object{"username": "timeline-viewer", "password": "timeline-fixture-123"}, 201).Result().Cookies()[0]
	router := chi.NewRouter()
	q.api.incidentChanges(router)
	for _, scope := range []string{"service", "host"} {
		req := httptest.NewRequest("GET", prefix+path+"?scope="+scope, nil)
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if scope == "host" {
			if w.Code != 403 {
				t.Fatal("viewer has host scope", w.Code)
			}
			continue
		}
		var response struct {
			Data struct{ Items []struct{ Evidence []object } }
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Data.Items) != 25 {
			t.Fatal("viewer service timeline", w.Code)
		}
		for _, row := range response.Data.Items {
			if len(row.Evidence) > 0 {
				t.Fatal("viewer received audit evidence")
			}
		}
	}
}
