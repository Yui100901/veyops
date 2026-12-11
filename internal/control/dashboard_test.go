package control

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testOverview(t *testing.T, q *request, user, project string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	failed, owned := uuid.NewString(), uuid.NewString()
	payload := object{"pipeline": object{"mode": "BUILD_ONLY", "definition": object{"nodes": []object{{"id": "n", "name": "compile", "type": "SHELL", "command": "private-command-fixture"}}}}}
	put := func(s string, args ...any) {
		t.Helper()
		if _, err := q.exec(s, args...); err != nil {
			t.Fatal(err)
		}
	}
	timestamp := now() + 1
	put(`insert into tasks(id,name,task_type,status,created_by,project_id,payload_json,created_at,updated_at) values(?,'failed build','PIPELINE','FAILED',?,?,?,?,?)`, failed, user, project, encode(payload), timestamp, timestamp)
	put(`insert into tasks(id,name,task_type,status,created_by,project_id,payload_json,idempotency_key,created_at,updated_at) values(?,'graph task','GRAPH_MODULE','SUCCESS',?,?,'{}',?,?,?)`, owned, user, project, "execution-flow:"+owned, timestamp+1, timestamp+1)
	view := data(call("GET", "dashboard", nil, 200))
	failures := view["recentFailedTasks"].([]any)
	if len(failures) == 0 || failures[0].(object)["id"] != failed || view["projects"].(float64) < 1 {
		t.Fatal("dashboard failed-task or project count")
	}
	var all struct{ Data []object }
	if err := json.Unmarshal(call("GET", "tasks", nil, 200).Body.Bytes(), &all); err != nil || len(all.Data) < 2 || all.Data[0]["id"] != owned {
		t.Fatal("task ordering", err)
	}
	res := call("GET", "tasks/"+failed, nil, 200)
	detail := data(res)
	if detail["canDelete"] != true || detail["deliveryStage"] != "BUILD" || detail["pipelineGraph"] == nil || strings.Contains(res.Body.String(), "private-command-fixture") {
		t.Fatal("task detail projection")
	}
	if linked := data(call("GET", "tasks/"+owned, nil, 200)); linked["canDelete"] != nil {
		t.Fatal("graph task advertised standalone deletion")
	}
	call("GET", "tasks/"+uuid.NewString(), nil, 404)
	activity := data(call("GET", "service-monitor-activity?limit=6", nil, 200))
	if activity["items"] == nil || activity["issues"] == nil || activity["monitoredLocations"] == nil {
		t.Fatal(activity)
	}
	call("GET", "service-monitor-activity?limit=101", nil, 400)
	put("update tasks set deleted_at=? where id in (?,?)", timestamp+2, failed, owned)
	call("GET", "tasks/"+failed, nil, 404)
}
