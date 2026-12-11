package control

import (
	"encoding/json"
	"github.com/google/uuid"
	"net/http/httptest"
	"testing"
)

func appTransferAdmission(t *testing.T, q *request, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object, host, owner, foreign string) {
	t.Helper()
	write := func(stmt string, args ...any) {
		t.Helper()
		if _, err := q.exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	ts, err := q.sshTargets([]string{host})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := fleetEndpoint(ts[0])
	plan := func(kind, actor, pin string, expires int64) string {
		id := uuid.NewString()
		write("insert into docker_app_transfers(id,kind,server_id,engine_id,endpoint,actor_id,package_id,request_json,fingerprint,expires_at) values(?,?,?,'engine',?,?,'package','{}','frozen-plan',?)", id, kind, host, pin, actor, expires)
		return id
	}
	confirm := func(id string, code int) object {
		return data(call("POST", "app-transfers/plans/"+id+"/confirm", nil, code))
	}
	list := func(path string) []object {
		var result struct{ Data []object }
		if err := json.Unmarshal(call("GET", path, nil, 200).Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.Data
	}
	confirm(uuid.NewString(), 404)
	confirm(plan("RESTORE", foreign, endpoint, now()+60000), 403)
	confirm(plan("RESTORE", owner, endpoint, now()-1), 409)
	confirm(plan("RESTORE", owner, "old-credential", now()+60000), 409)
	for _, kind := range []string{"BACKUP", "RESTORE"} {
		id := plan(kind, owner, endpoint, now()+60000)
		task := field(confirm(id, 201), "taskId")
		write("update docker_app_transfers set expires_at=0 where id=?", id)
		if task == "" || field(confirm(id, 201), "taskId") != task {
			t.Fatal("repeat confirmation lost its task", id)
		}
		var ledger, audits int
		var raw string
		if err := q.row("select payload_json,(select count(*) from task_targets where task_id=t.id and server_id=?),(select count(*) from audit_logs where resource_id=t.id and action='app-transfer.confirm') from tasks t where id=? and idempotency_key=? and task_type='APP_TRANSFER'", host, task, "app-transfer:"+id).Scan(&raw, &ledger, &audits); err != nil || ledger != 1 || audits != 1 {
			t.Fatal(err, ledger, audits)
		}
		var payload struct {
			AppTransferID string
			Targets       []sshTarget
		}
		if err := json.Unmarshal([]byte(raw), &payload); err != nil || payload.AppTransferID != id || len(payload.Targets) != 1 || payload.Targets[0] != ts[0] {
			t.Fatal("invalid worker payload", err)
		}
		write("insert into docker_app_transfer_items(plan_id,kind,name,status,detail,updated_at) values(?,'volume','orders','DONE','copied',0)", id)
		rows := list("app-transfers/tasks?taskId=" + task)
		if len(rows) != 1 || rows[0]["id"] != id || rows[0]["serverId"] != host || rows[0]["kind"] != kind || rows[0]["packageId"] != "package" {
			t.Fatal(rows)
		}
		items := list("app-transfers/tasks/" + id + "/items")
		if len(items) != 1 || items[0]["detail"] != "copied" {
			t.Fatal(items)
		}
		cleanup := "app-transfers/tasks/" + id + "/cleanup"
		call("POST", cleanup, nil, 409)
		write("update tasks set status='FAILED' where id=?", task)
		write("update docker_app_transfers set endpoint='changed' where id=?", id)
		call("POST", cleanup, nil, 409)
		// Other control scenarios require a server with no pending transfers.
		write("update tasks set status='SUCCESS' where id=?", task)
	}
	var count int
	if err := q.row("select count(*) from tasks where task_type='APP_TRANSFER'").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
}
