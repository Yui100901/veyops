package control

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/docker-manager/sdk/bundle"
)

// Exercise the public dm v1 SDK format, native registration and the same
// one-use ticket and key that another installation uses to import the file.
func TestNativeAppMedia(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := setupAppHTTP(t, driver, location)
		dir := t.TempDir()
		config := encode(object{"os": "linux", "architecture": "amd64", "rootfs": object{"type": "layers", "diff_ids": []string{}}})
		id := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(config)))
		inspect := fmt.Sprintf(`{"Id":%q,"Name":"/orders","Image":%q,"State":{"Status":"exited","Running":false},"Config":{"Image":"orders:1","Env":["KEY=private-fixture"]},"NetworkSettings":{"Networks":{"bridge":{}}},"HostConfig":{"NetworkMode":"bridge"}}`, strings.Repeat("b", 64), id)
		for name, data := range map[string][]byte{
			"manifest.json": []byte(`{"version":1,"container_name":"orders","inspect_file":"inspect.json","image_archive":"image.tar"}`),
			"inspect.json":  []byte(inspect),
			"image.tar":     savedImage(t, "orders:1", "amd64", false),
		} {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		archive, err := bundle.Pack(t.Context(), dir, filepath.Join(t.TempDir(), "orders.tgz"), bundle.PackOptions{})
		if err != nil {
			t.Fatal(err)
		}
		payload, err := os.ReadFile(archive)
		if err != nil {
			t.Fatal(err)
		}
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		part, err := w.CreateFormFile("media", "orders.tgz")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err = w.Close(); err != nil {
			t.Fatal(err)
		}
		upload := func(status int) object {
			t.Helper()
			return f.postApp(t, dmImportPath, w.FormDataContentType(), "", bytes.NewReader(body.Bytes()), status)
		}
		upload(403)
		f.put(t, "update users set role='ADMIN'")
		pkg := field(upload(201), "id")
		got, err := f.q.openAppPackage(t.Context(), pkg, t.TempDir())
		if err != nil || !strings.HasPrefix(field(got, "engine"), "dm-v1:") || len(items(got["images"])) != 1 || obj(items(got["images"])[0])["id"] != id || !strings.Contains(encode(got), "private-fixture") {
			t.Fatal("dm v1 registration", err)
		}
		key := hex.EncodeToString(bytes.Repeat([]byte{42}, 32))
		base := "app-transfers/packages/" + pkg
		ticket := field(f.postApp(t, base+"/export", "application/json", "", strings.NewReader(encode(object{"key": key})), 201), "ticket")
		download := func(status int) []byte {
			t.Helper()
			req := httptest.NewRequest("GET", prefix+base+"/download/"+ticket, nil)
			req.AddCookie(&http.Cookie{Name: "veyops_session", Value: f.token})
			out := httptest.NewRecorder()
			f.router.ServeHTTP(out, req)
			if out.Code != status || bytes.Contains(out.Body.Bytes(), []byte("private-")) {
				t.Fatalf("download status %d", out.Code)
			}
			return out.Body.Bytes()
		}
		f.put(t, "update users set role='OPERATOR'")
		download(403)
		f.put(t, "update users set role='ADMIN'")
		exported := download(200)
		download(404)
		imported := f.postApp(t, appImportPath, "application/octet-stream", key, bytes.NewReader(exported), 201)
		restored, err := f.q.openAppPackage(t.Context(), field(imported, "id"), t.TempDir())
		if err != nil || field(imported, "id") == pkg || jsJSON(got) != jsJSON(restored) {
			t.Fatal("portable archive changed", err)
		}
		testAppRestoreHTTP(t, f, field(imported, "id"), id)
	})
}

// Changing the target network identity after preview must not create a
// container. Retry binds a fresh plan to the same actor and pinned package.
func testAppRestoreHTTP(t *testing.T, f *imageHTTPFixture, pkg, image string) {
	t.Helper()
	var drift atomic.Bool
	var created atomic.Int32
	var owner atomic.Value
	candidate := strings.Repeat("c", 64)
	e := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("API-Version", "1.48")
		w.Header().Set("Content-Type", "application/json")
		p := strings.TrimPrefix(r.URL.Path, "/v1.48")
		switch p {
		case "/_ping":
			fmt.Fprint(w, "OK")
		case "/info":
			fmt.Fprint(w, `{"ID":"other"}`)
		case "/version":
			fmt.Fprint(w, `{"Os":"linux","Arch":"amd64"}`)
		case "/containers/json":
			fmt.Fprint(w, `[]`)
		case "/networks":
			fmt.Fprintf(w, `[{"Id":"net-%t","Name":"bridge","Scope":"local","Driver":"bridge"}]`, drift.Load())
		case "/volumes":
			fmt.Fprint(w, `{"Volumes":[]}`)
		case "/images/" + image + "/json":
			fmt.Fprintf(w, `{"Id":%q,"Os":"linux","Architecture":"amd64"}`, image)
		case "/containers/create":
			var b object
			if json.NewDecoder(r.Body).Decode(&b) != nil || r.URL.Query().Get("name") != "copy-orders" || b["Image"] != image || at(b, "Labels", transferOwnerLabel) != owner.Load() || !strings.Contains(encode(b["Env"]), "private-fixture") {
				t.Error("unexpected restore config")
			}
			created.Add(1)
			fmt.Fprintf(w, `{"Id":%q}`, candidate)
		case "/containers/" + candidate + "/json":
			fmt.Fprintf(w, `{"Id":%q,"Image":%q,"Config":{"Labels":{"io.veyops.app-transfer":%q}},"State":{"Status":"created","Running":false}}`, candidate, image, owner.Load())
		default:
			t.Error("unexpected target request", p)
			http.NotFound(w, r)
		}
	}))
	port, fp := (&runtimeLogFixture{}).forwardEngine(t, e)
	f.put(t, "update servers set port=?,host_key_fingerprint=? where id=?", port, fp, f.dest)
	f.put(t, "update users set role='OPERATOR'")
	f.startAppWorker(t)
	call := func(path string, body object, status int) object {
		t.Helper()
		return f.postApp(t, "app-transfers/"+path, "application/json", "", strings.NewReader(encode(body)), status)
	}
	options := object{"packageId": pkg, "prefix": "copy", "start": false, "empty": false, "volumeMap": object{}, "bindMap": object{}}
	plan := call("servers/"+f.dest+"/restore-preview", options, 201)
	original := field(plan, "id")
	if original == "" || plan["fingerprint"] != nil {
		t.Fatal("missing restore plan or exposed fingerprint", plan)
	}
	drift.Store(true)
	submit := func(id string) string {
		t.Helper()
		confirm := func() string { return field(call("plans/"+id+"/confirm", object{}, 201), "taskId") }
		task := confirm()
		if task == "" || task != confirm() {
			t.Fatal("restore confirmation repeated")
		}
		status, registered := f.waitAppTask(t, task)
		if registered != pkg {
			t.Fatal("package changed during restore")
		}
		return status
	}
	if status := submit(original); status != "FAILED" || created.Load() != 0 {
		t.Fatal("target drift ignored", status)
	}
	retry := "tasks/" + original + "/retry-preview"
	f.put(t, "update users set role='VIEWER'")
	call(retry, object{}, 403)
	f.put(t, "update users set role='OPERATOR'")
	next := field(call(retry, object{}, 201), "id")
	if next == "" || next == original {
		t.Fatal("missing fresh plan")
	}
	owner.Store(next)
	if status := submit(next); status != "SUCCESS" || created.Load() != 1 {
		t.Fatal("restore retry", status, created.Load())
	}
	call("tasks/"+next+"/retry-preview", object{}, 409)
	call("tasks/"+next+"/cleanup", object{}, 409)
}
