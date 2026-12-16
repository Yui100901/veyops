package control

import (
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func testAddressProbeAPI(t *testing.T, q *request, id string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	path := "service-addresses/" + id + "/probe"
	settings := data(call("GET", path, nil, 200))
	if settings["enabled"] != false || settings["revision"] != float64(0) || settings["summary"] != nil {
		t.Fatal(settings)
	}
	input := object{"enabled": true, "serverId": nil, "expectedRevision": 0, "intervalSeconds": 300, "failureThreshold": 2, "certificateWarningDays": 30}
	input["expectedUrl"] = "https://stale.invalid/old"
	call("PATCH", path, input, 409)
	input["expectedUrl"] = settings["url"]
	changed := data(call("PATCH", path, input, 200))
	delete(input, "expectedUrl") // Existing non-browser clients still use revision-only checks.
	if changed["revision"] != float64(1) || changed["summary"].(object)["status"] != "PENDING" {
		t.Fatal(changed)
	}
	call("PATCH", path, input, 409)
	input["expectedRevision"] = 1
	if same := data(call("PATCH", path, input, 200)); same["revision"] != float64(1) {
		t.Fatal(same)
	}
	input["serverId"] = uuid.NewString()
	call("PATCH", path, input, 400)
	input["serverId"] = nil
	if _, err := q.exec("insert into address_probe_samples(id,address_id,revision,checked_at,sample_json) values(?,?,1,1,?)", uuid.NewString(), id, `{"status":"DOWN","revision":1}`); err != nil {
		t.Fatal(err)
	}
	history := data(call("GET", path+"/history", nil, 200))
	if history["total"] != float64(1) || history["items"].([]any)[0].(object)["status"] != "DOWN" {
		t.Fatal(history)
	}
	call("GET", path+"/history?page=0", nil, 400)
	input["enabled"] = false
	disabled := data(call("PATCH", path, input, 200))
	if disabled["revision"] != float64(2) || disabled["summary"] != nil {
		t.Fatal(disabled)
	}
}
