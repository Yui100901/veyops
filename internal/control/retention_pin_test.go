package control

import (
	"github.com/google/uuid"
	"net/http/httptest"
	"testing"
)

func testRetentionPin(t *testing.T, q *request, project, service string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	exec := func(s string, args ...any) {
		t.Helper()
		if _, err := q.exec(s, args...); err != nil {
			t.Fatal(err)
		}
	}
	logical := uuid.NewString()
	const file, image = "retention-pin-a", "retention-pin-b"
	for _, a := range []struct{ id, storage string }{{file, "LOCAL_FILE"}, {image, "REGISTRY_IMAGE"}} {
		exec("insert into artifacts(id,logical_artifact_id,project_id,service_id,artifact_type,storage_type,storage_key,created_at) values(?,?,?,?,'FILE',?,'fixture',0)", a.id, logical, project, service, a.storage)
	}
	path := "artifact-retention/artifacts/" + logical + "/pin"
	pin := object{"pinned": true}
	call("PUT", path, object{"pinned": "true"}, 400)
	call("PUT", "artifact-retention/artifacts/"+uuid.NewString()+"/pin", pin, 404)
	exec("update artifacts set lifecycle_state='CLEANING' where id=?", image)
	call("PUT", path, pin, 409)
	count := func(want int) {
		t.Helper()
		var n int
		if err := q.row("select count(*) from artifacts where logical_artifact_id=? and pinned_at is not null", logical).Scan(&n); err != nil || n != want {
			t.Fatal(n, err)
		}
	}
	count(0)
	exec("update artifacts set lifecycle_state='ACTIVE',pruned_at=1 where id=?", image)
	result := data(call("PUT", path, pin, 200))
	if result["id"] != logical || result["pinnedAt"] == nil {
		t.Fatal(result)
	}
	count(2)
	result = data(call("PUT", path, object{"pinned": false}, 200))
	if at, ok := result["pinnedAt"]; !ok || at != nil {
		t.Fatal(result)
	}
	count(0)
	exec("delete from artifacts where logical_artifact_id=?", logical)
}
