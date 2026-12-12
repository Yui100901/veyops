package control

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

func TestFleetReadback(t *testing.T) {
	id := "sha256:" + strings.Repeat("a", 64)
	volume := fleetResource{"a", "volume", "spare", selectionHash([]any{"a", "spare", "2026-01-01T00:00:00Z", "local", "local", nil, nil})}
	const original = `{"Name":"spare","Driver":"local","Scope":"local","CreatedAt":"2026-01-01T00:00:00Z"}`
	for _, tc := range []struct {
		name            string
		resource        fleetResource
		path, body      string
		code            int
		endEngine, want string
	}{
		{"absent-image", fleetResource{"a", "image", id, "snapshot"}, "/images/" + id + "/json", "{}", 404, "a", "ABSENT"},
		{"present-image", fleetResource{"a", "image", id, selectionHash([]any{"a", id, []string{}, []string{}, int64(0)})}, "/images/" + id + "/json", fmt.Sprintf(`{"Id":%q,"Created":"1970-01-01T00:00:00Z"}`, id), 200, "a", "PRESENT"},
		{"retagged-image", fleetResource{"a", "image", id, selectionHash([]any{"a", id, []string{"orders:prod"}, []string{}, int64(0)})}, "/images/" + id + "/json", fmt.Sprintf(`{"Id":%q,"Created":"1970-01-01T00:00:00Z"}`, id), 200, "a", "CHANGED"},
		{"same-volume", volume, "/volumes/spare", original, 200, "a", "PRESENT"},
		{"reused-volume-name", volume, "/volumes/spare", strings.Replace(original, "01-01", "02-01", 1), 200, "a", "CHANGED"},
		{"lost-response", volume, "/volumes/spare", "{}", 503, "a", "UNKNOWN"},
		{"changed-engine-after-404", volume, "/volumes/spare", "{}", 404, "b", "UNKNOWN"},
		{"unexpected-resource", volume, "/volumes/spare", "{}", 200, "a", "UNKNOWN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var infoCalls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected Engine method %s", r.Method)
				}
				w.Header().Set("Content-Type", "application/json")
				switch strings.TrimPrefix(r.URL.Path, "/v1.49") {
				case "/info":
					engine := "a"
					if infoCalls.Add(1) > 1 {
						engine = tc.endEngine
					}
					fmt.Fprintf(w, `{"ID":%q}`, engine)
				case tc.path:
					w.WriteHeader(tc.code)
					fmt.Fprint(w, tc.body)
				default:
					t.Errorf("unexpected observation of %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer s.Close()
			c, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(s.URL, "http://")), client.WithAPIVersion("1.49"))
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if got := inspectFleetResource(t.Context(), c, tc.resource); got.Status != tc.want {
				t.Fatal(got)
			}
		})
	}
}

// The SSH fixture rotates its key on each call. A terminal task with a lost
// receipt must retain uncertainty when the pinned endpoint cannot be verified.
func testFleetReceiptRoutes(t *testing.T, q *request, server, actor string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object, serve func()) {
	t.Helper()
	exec := func(s string, args ...any) {
		t.Helper()
		if _, err := q.exec(s, args...); err != nil {
			t.Fatal(err)
		}
	}
	batch, item, task := uuid.NewString(), uuid.NewString(), uuid.NewString()
	ts, err := q.sshTargets([]string{server})
	if err != nil {
		t.Fatal(err)
	}
	plan := object{"endpoint": fleetEndpoint(ts[0]), "value": object{"engine": "engine-a", "kind": "volume", "name": "spare", "identity": "frozen"}}
	exec("insert into tasks(id,task_type,status,created_by,payload_json,created_at,updated_at) values(?,'DOCKER_FLEET','RUNNING',?,'{}',0,0)", task, actor)
	defer exec("delete from tasks where id=?", task)
	exec("insert into docker_fleet_batches(id,kind,actor,options,created_at,expires_at,attempt) values(?,'CLEAN',?,'{}',0,0,1)", batch, actor)
	defer exec("delete from docker_fleet_batches where id=?", batch)
	exec("insert into docker_fleet_items(id,batch_id,server_id,name,item_kind,plan,status,message,task_id,attempt,observed_at) values(?,?,?,'spare','volume',?,'RUNNING','',?,1,0)", item, batch, server, encode(plan), task)
	path := "docker-fleet/items/" + item + "/recheck"
	get := func() object { return data(call("GET", "docker-fleet/"+batch, nil, 200))["items"].([]any)[0].(object) }
	if row := get(); row["canRecheck"] != false || row["status"] != "RUNNING" || row["plan"] != nil || row["resource"].(object)["identity"] != "frozen" {
		t.Fatal(row)
	}
	call("POST", path, nil, 409)
	exec("update tasks set status='NEEDS_ATTENTION' where id=?", task)
	if row := get(); row["canRecheck"] != true || row["status"] != "UNKNOWN" {
		t.Fatal(row)
	}
	t.Run("standalone readback key", func(t *testing.T) {
		t.Setenv("ENCRYPTION_KEY", "")
		t.Setenv("NODE_ENV", "production")
		vault := q.api.Vault
		q.api.Vault = nil
		defer func() { q.api.Vault = vault }()
		call("POST", path, nil, 503)
		if row := get(); row["observed_at"] != float64(0) {
			t.Fatal("failed connection setup persisted a receipt", row)
		}
		t.Setenv("ENCRYPTION_KEY", strings.Repeat("00", 32))
		serve()
		if row := data(call("POST", path, nil, 200)); row["status"] != "UNKNOWN" {
			t.Fatal(row)
		}
	})
	row := get()
	if row["status"] != "UNKNOWN" || row["observed_at"].(float64) <= 0 || row["taskStatus"] != "NEEDS_ATTENTION" {
		t.Fatal(row)
	}
	var audits int
	if err := q.row("select count(*) from audit_logs where action='docker.fleet.recheck' and resource_id=? and user_id=?", item, actor).Scan(&audits); err != nil || audits != 1 {
		t.Fatal(audits, err)
	}
	plan["endpoint"] = "rotated"
	exec("update docker_fleet_items set plan=? where id=?", encode(plan), item)
	call("POST", path, nil, 409)
	exec("update docker_fleet_items set status='DONE' where id=?", item)
	call("POST", path, nil, 409)
}
