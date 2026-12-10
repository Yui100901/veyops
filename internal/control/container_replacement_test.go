package control

import (
	"github.com/google/uuid"
	"net/http/httptest"
	"testing"
	"time"
)

func testReplacementClaim(t *testing.T, q *request, server, actor string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	base := "servers/" + server + "/container-recreations/"
	stamp := now()
	insert := func(created int64) string {
		id := uuid.NewString()
		_, e := q.exec("insert into container_recreations(id,server_id,actor_id,engine_id,container_id,summary_json,fingerprint,status,step,cutover,message,created_at,updated_at) values(?,?,?,?,?,'{}','go1:fixture','PREVIEW','PREVIEW',0,'',?,?)", id, server, actor, "daemon", "container", created, stamp)
		if e != nil {
			t.Fatal(e)
		}
		return id
	}
	expired := insert(stamp - 601000)
	call("POST", base+expired+"/execute", nil, 409)
	first := insert(stamp)
	second := insert(stamp)
	call("POST", base+first+"/execute", nil, 201)
	again := data(call("POST", base+first+"/execute", nil, 201))
	if again["status"] != "RUNNING" {
		t.Fatal(again)
	}
	call("POST", base+second+"/execute", nil, 409)
	job, e := q.api.ClaimReplacement(t.Context())
	if e != nil || job == nil {
		t.Fatal("confirmed task was not claimed", e)
	}
	other, e := q.api.ClaimReplacement(t.Context())
	if e != nil || other != nil {
		t.Fatal("double claim", e)
	}
	_, e = q.exec("update container_recreations set step='CREATING',updated_at=? where id=?", stamp-(7*time.Minute).Milliseconds(), first)
	if e != nil {
		t.Fatal(e)
	}
	secondJob, e := q.api.ClaimReplacement(t.Context())
	if e != nil || secondJob != nil {
		t.Fatal("uncertain create was replayed", e)
	}
	job(t.Context())
	var status, step string
	if e = q.row("select status,step from container_recreations where id=?", first).Scan(&status, &step); e != nil || status != "RESTORING" || step != "CREATING" {
		t.Fatal("lost owner changed receipt", status, step, e)
	}
	_, e = q.exec("delete from container_recreations where id in (?,?,?)", first, second, expired)
	if e != nil {
		t.Fatal(e)
	}
}
