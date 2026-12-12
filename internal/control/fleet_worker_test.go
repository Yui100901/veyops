package control

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/go-chi/chi/v5"
)

type fleetRegistryMock func(*http.Request) (*http.Response, error)

func (f fleetRegistryMock) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFleetPreviewWorker(t *testing.T) { controlDatabases(t, testFleetPreviewWorker) }
func testFleetPreviewWorker(t *testing.T, driver, location string) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	f := setupImageHTTP(t, driver, location)
	api := f.q.api
	router := chi.NewRouter()
	api.Register(router, map[string]bool{"fleet-submissions": true}, "test")
	call := func(path string, b object, status int) object {
		t.Helper()
		r := httptest.NewRequest("POST", prefix+"docker-fleet/"+path, strings.NewReader(encode(b)))
		r.AddCookie(&http.Cookie{Name: "veyops_session", Value: f.token})
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		var data struct{ Data object }
		if json.Unmarshal(w.Body.Bytes(), &data) != nil || w.Code != status || strings.Contains(w.Body.String(), "private-") || strings.Contains(w.Body.String(), "registryPins") {
			t.Fatalf("%s got %d expected %d: %s", path, w.Code, status, w.Body.String())
		}
		return data.Data
	}
	saved := savedImage(t, "shop:v1", "amd64", false)
	config := encode(object{"os": "linux", "architecture": "amd64", "rootfs": object{"type": "layers", "diff_ids": []string{}}})
	id := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(config)))
	manifest := encode(object{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json", "layers": []any{}, "config": object{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": id, "size": len(config)}})
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifest)))
	var drift, tagged, pulled, volRemoved, invalidArchive atomic.Bool
	var deletes, exports, pulls, tags atomic.Int32
	api.RegistryTransport = fleetRegistryMock(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "example.org" || r.Method != "GET" {
			return nil, fmt.Errorf("unexpected registry request")
		}
		w := httptest.NewRecorder()
		switch r.URL.Path {
		case "/v2/shop/manifests/v1":
			if drift.Load() {
				fmt.Fprint(w, manifest+" ")
			} else {
				fmt.Fprint(w, manifest)
			}
		case "/v2/shop/blobs/" + id:
			fmt.Fprint(w, config)
		default:
			http.Error(w, "not found", 404)
		}
		return w.Result(), nil
	})
	vol := object{"Name": "orders", "Driver": "local", "Scope": "local", "CreatedAt": "2025-01-01T00:00:00Z", "UsageData": object{"Size": 68, "RefCount": 0}}
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("API-Version", "1.48")
		w.Header().Set("Content-Type", "application/json")
		p := strings.TrimPrefix(r.URL.Path, "/v1.48")
		switch {
		case p == "/_ping":
			fmt.Fprint(w, "OK")
		case p == "/info":
			fmt.Fprint(w, `{"ID":"local","Architecture":"x86_64","SystemTime":"2026-02-01T00:00:00Z"}`)
		case p == "/version":
			fmt.Fprint(w, `{"Os":"linux","Arch":"amd64"}`)
		case p == "/images/json":
			fmt.Fprintf(w, `[{"Id":%q,"RepoTags":["shop:v1"],"Created":111,"Size":90}]`, id)
		case p == "/containers/json":
			fmt.Fprint(w, `[]`)
		case p == "/volumes":
			fmt.Fprint(w, encode(object{"Volumes": []object{vol}}))
		case p == "/system/df":
			fmt.Fprint(w, encode(object{"Images": []object{{"Id": id, "SharedSize": 20}}, "Volumes": []object{vol}}))
		case p == "/volumes/orders" && r.Method == "DELETE":
			if r.URL.Query().Get("force") == "1" {
				t.Error("forced removal")
			}
			deletes.Add(1)
			volRemoved.Store(true)
			w.WriteHeader(204)
		case p == "/volumes/orders" && !volRemoved.Load():
			fmt.Fprint(w, encode(vol))
		case p == "/images/get":
			exports.Add(1)
			w.Header().Set("Content-Type", "application/x-tar")
			if invalidArchive.Load() {
				w.Write([]byte("wrong tar"))
			} else {
				w.Write(saved)
			}
		case p == "/images/create" && r.Method == "POST":
			if r.URL.Query().Get("tag") != digest {
				t.Errorf("expected pinned digest, got %s", r.URL)
			}
			pulls.Add(1)
			pulled.Store(true)
			fmt.Fprint(w, `{"status":"ok"}`)
		case p == "/images/"+id+"/tag" && r.Method == "POST":
			if r.URL.Query().Get("repo") != "example.org/cache/shop" || r.URL.Query().Get("tag") != "v1" {
				t.Error(r.URL)
			}
			tags.Add(1)
			tagged.Store(true)
			w.WriteHeader(201)
		case p == "/images/shop:v1/json" || p == "/images/"+id+"/json" || p == "/images/example.org/shop@"+digest+"/json" && pulled.Load() || p == "/images/example.org/cache/shop:v1/json" && tagged.Load():
			fmt.Fprintf(w, `{"Id":%q,"RepoTags":["shop:v1"],"Os":"linux","Architecture":"amd64","Created":"1970-01-01T00:01:51Z"}`, id)
		default:
			if r.Method != "GET" {
				t.Error("unexpected mutation", r.Method, r.URL)
			}
			http.Error(w, `{"message":"not found"}`, 404)
		}
	}))
	port, fp := (&runtimeLogFixture{}).forwardEngine(t, engine)
	f.put(t, "update servers set port=?,host_key_fingerprint=? where id=?", port, fp, f.server)
	preview := func(kind string) object {
		t.Helper()
		refs := []string{"shop:v1"}
		if kind == "CLEAN" {
			refs = []string{}
		}
		return call("preview", object{"kind": kind, "servers": []string{f.server}, "platform": "linux/amd64", "refs": refs, "separate": false, "replace": false, "prefix": "cache", "sourceRegistry": f.registry}, 201)
	}
	item := func(b object, kind, status string) string {
		t.Helper()
		for _, raw := range b["items"].([]any) {
			row := obj(raw)
			if row["item_kind"] == kind && row["status"] == status {
				return field(row, "id")
			}
		}
		t.Fatalf("wanted %s %s in %s", kind, status, encode(b))
		return ""
	}
	confirm := func(b object, i string, volumes bool, status int) {
		t.Helper()
		call(field(b, "id")+"/confirm", object{"attempt": 0, "items": []string{i}, "volumes": volumes}, status)
	}
	wait := func(i, status, task string) {
		t.Helper()
		var got, job, message string
		for end := time.Now().Add(12 * time.Second); time.Now().Before(end); {
			err := f.q.row("select i.status,t.status,i.message from docker_fleet_items i join tasks t on t.id=i.task_id where i.id=?", i).Scan(&got, &job, &message)
			if err != nil {
				t.Fatal(err)
			}
			if fleetFinalTask(job) {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if got != status || job != task {
			t.Fatalf("wanted %s %s, got %s %s %s", status, task, got, job, message)
		}
	}
	call("preview", object{"kind": "CLEAN", "servers": []string{f.server, f.server}, "platform": "linux/amd64", "refs": []string{}, "separate": false, "replace": false, "prefix": ""}, 400)
	clean := preview("CLEAN")
	i := item(clean, "image", "READY")
	confirm(clean, i, false, 403)
	f.put(t, "update users set role='ADMIN'")
	confirm(clean, item(clean, "volume", "READY"), false, 400)
	confirm(clean, i, false, 201)
	confirm(clean, i, false, 201)
	f.put(t, "insert into docker_fleet_pins(engine_id,kind,name,actor,created_at) values('local','image',?,'u',0)", id)
	b := preview("CLEAN")
	confirm(b, item(b, "image", "PROTECTED"), false, 400)
	volume := item(b, "volume", "READY")
	confirm(b, volume, true, 201)
	sync := preview("SYNC")
	pending := item(sync, "sync", "READY")
	f.put(t, "update registries set registry_url='other.example.org'")
	confirm(sync, pending, false, 409)
	f.put(t, "update registries set registry_url='example.org'")
	confirm(sync, pending, false, 201)
	drift.Store(true)
	queue := taskworker.NewQueue(api.Database)
	queue.DockerFleet = true
	host := taskworker.NewHost(queue, nil, dir, 1)
	host.DockerFleet = api.DockerFleet(dir)
	api.WakeWorker = host.Wake
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- host.Run(ctx) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	wait(i, "SKIPPED", "SUCCESS")
	wait(volume, "DONE", "SUCCESS")
	wait(pending, "FAILED", "FAILED")
	if deletes.Load() != 1 || pulls.Load() != 0 {
		t.Fatal("protected image or changed source was modified")
	}
	drift.Store(false)
	for range 2 {
		b := preview("SYNC")
		id := item(b, "sync", "READY")
		confirm(b, id, false, 201)
		wait(id, "DONE", "SUCCESS")
	}
	if tags.Load() != 1 || pulls.Load() != 1 {
		t.Fatal("duplicate synchronization", tags.Load(), pulls.Load())
	}
	b = preview("EXPORT")
	set := item(b, "set", "READY")
	confirm(b, set, false, 201)
	wait(set, "DONE", "SUCCESS")
	req := httptest.NewRequest("GET", prefix+"docker-fleet/items/"+set+"/download", nil)
	req.AddCookie(&http.Cookie{Name: "veyops_session", Value: f.token})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	if response.Code != 200 {
		t.Fatal(response.Code, response.Body)
	}
	gz, err := gzip.NewReader(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(gz)
	if err != nil || !bytes.Equal(saved, body) {
		t.Fatal("wrong download", err)
	}
	gz.Close()
	invalidArchive.Store(true)
	b = preview("EXPORT")
	set = item(b, "set", "READY")
	confirm(b, set, false, 201)
	wait(set, "FAILED", "FAILED")
	if exports.Load() != 2 {
		t.Fatal("wrong export count")
	}
}
