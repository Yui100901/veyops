package control

import (
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func testTaskCancel(t *testing.T, q *request, user string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	call("POST", "tasks/"+uuid.NewString()+"/cancel", nil, 404)
	for _, initial := range []string{"PENDING", "RUNNING"} {
		id := uuid.NewString()
		if _, err := q.exec("insert into tasks(id,task_type,status,created_by,payload_json,created_at,updated_at) values(?,'COMMAND',?,?,'{}',0,0)", id, initial, user); err != nil {
			t.Fatal(err)
		}
		if _, err := q.exec("insert into task_targets(id,task_id,server_name_snapshot,host_snapshot,status) values(?,?,'host','host',?)", uuid.NewString(), id, initial); err != nil {
			t.Fatal(err)
		}
		path := "tasks/" + id + "/cancel"
		want, target := "CANCELLED", "CANCELLED"
		if initial == "RUNNING" {
			want, target = "CANCEL_REQUESTED", "RUNNING"
		}
		if row := data(call("POST", path, nil, 201)); row["status"] != want || row["id"] != id {
			t.Fatal(row)
		}
		var state string
		if err := q.row("select status from task_targets where task_id=?", id).Scan(&state); err != nil || state != target {
			t.Fatal(state, err)
		}
		if initial == "PENDING" {
			call("POST", path, nil, 400)
		} else {
			call("POST", path, nil, 201)
		}
	}
}
