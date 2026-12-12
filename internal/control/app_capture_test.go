package control

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/go-chi/chi/v5"
)

func setupAppHTTP(t *testing.T, driver, location string) *imageHTTPFixture {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	f := setupImageHTTP(t, driver, location)
	r := chi.NewRouter()
	f.q.api.Register(r, map[string]bool{"application-packages": true}, "test")
	f.router = r
	return f
}

func (f *imageHTTPFixture) postApp(t *testing.T, path, content, key string, body io.Reader, status int) object {
	t.Helper()
	req := httptest.NewRequest("POST", prefix+path, body)
	req.AddCookie(&http.Cookie{Name: "veyops_session", Value: f.token})
	req.Header.Set("Content-Type", content)
	if key != "" {
		req.Header.Set("X-Veyops-Recovery-Key", key)
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	var res struct{ Data object }
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || w.Code != status || strings.Contains(w.Body.String(), "private-") {
		t.Fatalf("%s got %d want %d: %s", path, w.Code, status, w.Body.String())
	}
	return res.Data
}

func TestNativeAppPackaging(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := setupAppHTTP(t, driver, location)
		q := f.q
		m := object{"version": 1, "engine": "engine", "created": 0, "volumes": []any{}, "networks": []any{object{"name": "bridge", "driver": "bridge", "internal": false}}, "images": []any{object{"id": f.id, "platform": "linux/amd64"}}, "containers": []any{object{"id": strings.Repeat("a", 64), "name": "app", "image": f.id, "config": object{"Env": []string{"KEY=private-fixture"}}, "running": false, "ports": []any{}, "mounts": []any{}, "networks": []any{object{"name": "bridge", "aliases": []any{}}}, "readonlyRoot": false, "restart": object{"Name": "no", "MaximumRetryCount": 0}}}}
		_, _, path, err := q.sealApp(t.Context(), t.TempDir(), m)
		if err != nil {
			t.Fatal(err)
		}
		buf, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		key := bytes.Repeat([]byte{1}, 32)
		header, err := q.api.Vault.RewrapPackageHeader(buf[:80], key)
		if err != nil {
			t.Fatal(err)
		}
		copy(buf, header)
		call := func(status int) object {
			t.Helper()
			return f.postApp(t, appImportPath, "application/octet-stream", hex.EncodeToString(key), bytes.NewReader(buf), status)
		}
		call(403)
		f.put(t, "update users set role='ADMIN'")
		buf[len(buf)-1] ^= 1
		call(409)
		buf[len(buf)-1] ^= 1
		t.Setenv("VEYOPS_APP_REQUIRE_SIGNATURE", "1")
		call(409)
		t.Setenv("VEYOPS_APP_REQUIRE_SIGNATURE", "")
		id := field(call(201), "id")
		got, err := q.openAppPackage(t.Context(), id, t.TempDir())
		if err != nil || jsJSON(got) != jsJSON(m) {
			t.Fatal("could not reopen re-encrypted package", err)
		}
		var n int
		var raw string
		if err = q.row("select (select count(*) from docker_app_packages),summary_json from docker_app_packages where id=?", id).Scan(&n, &raw); err != nil || n != 1 || strings.Contains(raw, "private-") {
			t.Fatal("package metadata", n, err)
		}
		obj(items(m["containers"])[0])["config"] = object{"HostConfig": object{"Privileged": true}}
		if _, _, _, err = q.sealApp(t.Context(), t.TempDir(), m); err == nil {
			t.Fatal("unsafe config accepted")
		}
	})
}

func TestNativeAppWorker(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := setupAppHTTP(t, driver, location)
		id := strings.Repeat("b", 64)
		var changed atomic.Bool
		e := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("API-Version", "1.48")
			w.Header().Set("Content-Type", "application/json")
			p := strings.TrimPrefix(r.URL.Path, "/v1.48")
			switch p {
			case "/_ping":
				fmt.Fprint(w, "OK")
			case "/info":
				fmt.Fprint(w, `{"ID":"engine"}`)
			case "/containers/json":
				fmt.Fprintf(w, `[{"Id":%q,"State":"exited","Names":["/app"],"Mounts":[{"Type":"volume","Name":"db","RW":true}]}]`, id)
			case "/volumes/db":
				fmt.Fprint(w, `{"Name":"db","Driver":"local","Scope":"local"}`)
			case "/system/df":
				fmt.Fprint(w, `{"Volumes":[{"Name":"db","UsageData":{"Size":42}}]}`)
			case "/networks":
				fmt.Fprint(w, `[]`)
			case "/volumes":
				fmt.Fprint(w, `{"Volumes":[]}`)
			case "/containers/" + id + "/json":
				fmt.Fprintf(w, `{"Id":%q,"Name":"/app","Image":%q,"State":{"Status":"exited","Running":false},"Config":{"Env":["KEY=private-fixture"],"Tty":%t},"NetworkSettings":{"Networks":{"bridge":{}}},"Mounts":[{"Type":"volume","Name":"db","Destination":"/var/db","RW":true}],"HostConfig":{"NetworkMode":"bridge","Binds":["db:/var/db"]}}`, id, f.id, changed.Load())
			case "/images/" + f.id + "/json":
				fmt.Fprintf(w, `{"Id":%q,"Os":"linux","Architecture":"amd64"}`, f.id)
			case "/networks/bridge":
				fmt.Fprint(w, `{"Id":"network","Name":"bridge","Driver":"bridge","Internal":false}`)
			default:
				t.Error("unexpected engine request", r.Method, p)
				http.NotFound(w, r)
			}
		}))
		port, fp := (&runtimeLogFixture{}).forwardEngine(t, e)
		f.put(t, "update servers set port=?,host_key_fingerprint=? where id=?", port, fp, f.server)
		f.startAppWorker(t)
		blocked := f.postApp(t, "app-transfers/servers/"+f.server+"/backup-preview", "application/json", "", strings.NewReader(encode(object{"name": "orders", "ids": []string{id}, "volumes": []string{"db"}, "offline": false, "quiesced": false})), 201)
		if blocked["id"] != nil || len(items(blocked["blocks"])) == 0 {
			t.Fatal("missing stop-write acknowledgement was accepted")
		}
		for _, drift := range []bool{false, true} {
			preview := f.postApp(t, "app-transfers/servers/"+f.server+"/backup-preview", "application/json", "", strings.NewReader(encode(object{"name": "orders", "ids": []string{id}, "volumes": []string{}, "offline": false, "quiesced": false})), 201)
			vols := items(at(preview, "source", "volumes"))
			if len(vols) != 1 || obj(vols[0])["estimatedBytes"] != float64(42) {
				t.Fatal("volume usage missing", vols)
			}
			changed.Store(drift)
			confirm := func() string {
				return field(f.postApp(t, "app-transfers/plans/"+field(preview, "id")+"/confirm", "application/json", "", nil, 201), "taskId")
			}
			task := confirm()
			if task == "" || confirm() != task {
				t.Fatal("non-idempotent submission")
			}
			status, pkg := f.waitAppTask(t, task)
			if drift {
				if status != "FAILED" {
					t.Fatalf("drift result %s", status)
				}
				if _, err := f.q.openAppPackage(t.Context(), pkg, t.TempDir()); err == nil {
					t.Fatal("registered after drift")
				}
				continue
			}
			if status != "SUCCESS" {
				r, _ := f.q.rows("select * from task_targets where task_id=?", task)
				t.Fatal(status, r)
			}
			m, err := f.q.openAppPackage(t.Context(), pkg, t.TempDir())
			if err != nil || !strings.Contains(encode(m), "private-fixture") {
				t.Fatal("worker package", err)
			}
		}
	})
}

func (f *imageHTTPFixture) startAppWorker(t *testing.T) {
	t.Helper()
	api := f.q.api
	queue := taskworker.NewQueue(api.Database)
	queue.AppTransfers = true
	host := taskworker.NewHost(queue, nil, taskLogDir(), 1)
	host.AppTransfer = api.AppTransfer
	api.WakeWorker = host.Wake
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- host.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})

}
func (f *imageHTTPFixture) waitAppTask(t *testing.T, task string) (string, string) {
	t.Helper()
	var status, pkg string
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); {
		if err := f.q.row("select t.status,p.package_id from tasks t join docker_app_transfers p on t.id=p.task_id where t.id=?", task).Scan(&status, &pkg); err != nil {
			t.Fatal(err)
		}
		if fleetFinalTask(status) {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	return status, pkg
}
