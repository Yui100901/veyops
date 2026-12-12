package control

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
)

func testRecoveryQueue(t *testing.T, q *request, server, actor string, call func(string, string, object, int) *httptest.ResponseRecorder) {
	t.Helper()
	id := uuid.NewString()
	stamp := now()
	_, e := q.exec("insert into container_recreations(id,server_id,actor_id,engine_id,container_id,summary_json,fingerprint,status,step,cutover,message,created_at,updated_at) values(?,?,?,?,?,'{}','fp','NEEDS_RECOVERY','CREATING',0,'',?,?)", id, server, actor, "daemon", "source", stamp, stamp)
	if e != nil {
		t.Fatal(e)
	}
	path := "servers/" + server + "/container-recreations/" + id + "/recover"
	call("POST", path, nil, 201)
	work, e := q.api.ClaimRecovery(t.Context())
	if e != nil || work != nil {
		t.Fatal("ambiguous create was claimed too early", e)
	}
	if _, e = q.exec("update container_recreations set updated_at=? where id=?", stamp-181000, id); e != nil {
		t.Fatal(e)
	}
	call("POST", path, nil, 201)
	call("POST", path, nil, 201)
	work, e = q.api.ClaimRecovery(t.Context())
	if e != nil || work == nil {
		t.Fatal("missing confirmed recovery", e)
	}
	second, e := q.api.ClaimRecovery(t.Context())
	if e != nil || second != nil {
		t.Fatal("duplicate owner", e)
	}
	// Simulate serve exiting between claiming the receipt and contacting the Engine.
	if _, e = q.exec("update container_recreations set updated_at=? where id=?", stamp-(7*time.Minute).Milliseconds(), id); e != nil {
		t.Fatal(e)
	}
	replacement, e := q.api.ClaimRecovery(t.Context())
	if e != nil || replacement == nil {
		t.Fatal("abandoned lease was not recovered", e)
	}
	work(t.Context())
	var status string
	if e = q.row("select status from container_recreations where id=?", id).Scan(&status); e != nil || status != "RESTORING" {
		t.Fatal("superseded owner wrote a result", status, e)
	}
	replacement(t.Context())
	if e = q.row("select status from container_recreations where id=?", id).Scan(&status); e != nil || status != "NEEDS_RECOVERY" {
		t.Fatal("unverifiable receipt was not retained", status, e)
	}
	call("GET", "servers/"+server+"/container-recreations", nil, 200)
}
