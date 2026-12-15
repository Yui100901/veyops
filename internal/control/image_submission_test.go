package control

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type imageHTTPFixture struct {
	q                                                *request
	router                                           http.Handler
	server, dest, token, id, registry                string
	changed, busy, moved, rotated, offline, replaced atomic.Bool
	probes                                           atomic.Int32
}

func setupImageHTTP(t *testing.T, driver, location string) *imageHTTPFixture {
	t.Helper()
	db, err := store.Open(t.Context(), driver, location, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err = db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	a := New(db, false)
	a.Vault, _ = secrets.New(make([]byte, 32))
	router := chi.NewRouter()
	a.Register(router, map[string]bool{"image-operations": true}, "test")
	f := &imageHTTPFixture{q: a.recoveryRequest(t.Context()), router: router, server: uuid.NewString(), dest: uuid.NewString(), registry: uuid.NewString(), token: randomHex(32), id: "sha256:" + strings.Repeat("a", 64)}
	f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at) values('u','operator','x','OPERATOR',0,0)")
	f.put(t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('session','u',?,?,0)", tokenHash(f.token), now()+300000)
	creds, err := a.Vault.Seal(map[string]string{"password": "private-host"})
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values('ssh','key','SSH_PASSWORD',?,?,?,'u',0,0)", creds.Ciphertext, creds.Nonce, creds.Tag)
	f.put(t, "insert into registries(id,name,registry_url,created_at) values(?,'registry','example.org',0)", f.registry)
	for _, id := range []string{f.server, f.dest} {
		e := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("API-Version", "1.48")
			w.Header().Set("Content-Type", "application/json")
			if r.Method != "GET" && r.Method != "HEAD" {
				t.Error("unexpected remote write", r.Method, r.URL)
				w.WriteHeader(403)
				return
			}
			p := strings.TrimPrefix(r.URL.Path, "/v1.48")
			switch {
			case p == "/_ping":
				fmt.Fprint(w, "OK")
			case p == "/info":
				f.probes.Add(1)
				if id == f.dest && f.offline.Load() {
					w.WriteHeader(503)
					return
				}
				if f.rotated.Swap(false) {
					f.put(t, "update servers set username='other' where id=?", id)
				}
				engine := id
				if f.replaced.Load() {
					engine += "-replacement"
				}
				fmt.Fprintf(w, `{"ID":%q,"Architecture":"x86_64"}`, engine)
			case p == "/version":
				fmt.Fprint(w, `{"Os":"linux","Arch":"amd64"}`)
			case p == "/images/json":
				created := 111
				if f.changed.Load() {
					created++
				}
				fmt.Fprintf(w, `[{"Id":%q,"RepoTags":["shop:v1"],"Created":%d}]`, f.id, created)
			case p == "/containers/json":
				if f.busy.Load() {
					fmt.Fprintf(w, `[{"ImageID":%q}]`, f.id)
				} else {
					fmt.Fprint(w, `[]`)
				}
			case p == "/system/df":
				fmt.Fprint(w, `{"Images":[]}`)
			case strings.HasPrefix(p, "/images/") && strings.HasSuffix(p, "/json"):
				if p == "/images/shop:v1/json" || p == "/images/"+f.id+"/json" {
					got := f.id
					if f.moved.Load() {
						got = "sha256:" + strings.Repeat("b", 64)
					}
					fmt.Fprintf(w, `{"Id":%q,"RepoTags":["shop:v1"],"Os":"linux","Architecture":"amd64"}`, got)
				} else {
					http.Error(w, `{"message":"not found"}`, 404)
				}
			default:
				t.Error("unexpected engine request", p)
				http.NotFound(w, r)
			}
		}))
		port, fp := (&runtimeLogFixture{}).forwardEngine(t, e)
		f.put(t, "insert into servers(id,name,host,port,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,?,'127.0.0.1',?,'ops','ssh',?,0,0)", id, id, port, fp)
	}
	return f
}

func (f *imageHTTPFixture) put(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.q.exec(sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *imageHTTPFixture) post(t *testing.T, path, contentType string, body io.Reader, status int) object {
	t.Helper()
	req := httptest.NewRequest("POST", prefix+"images/"+path, body)
	req.AddCookie(&http.Cookie{Name: "veyops_session", Value: f.token})
	req.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	var res struct{ Data object }
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || w.Code != status || strings.Contains(w.Body.String(), "private-") {
		t.Fatalf("%s got %d want %d: %s", path, w.Code, status, w.Body.String())
	}
	return res.Data
}

func (f *imageHTTPFixture) load(t *testing.T, task object) imageAction {
	t.Helper()
	var raw string
	if err := f.q.row("select payload_json from tasks where id=? and task_type='IMAGE_OPERATION'", task["id"]).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var p struct {
		ImageOperation imageAction
		Targets        []sshTarget
		Steps          []object
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil || len(p.Targets) == 0 || len(p.Steps) != 1 || p.Steps[0]["command"] != "" || strings.Contains(raw, "private-") {
		t.Fatal("invalid task payload", err)
	}
	return p.ImageOperation
}

func TestImageSubmissions(t *testing.T) { controlDatabases(t, testImageSubmissions) }
func testImageSubmissions(t *testing.T, driver, location string) {
	f := setupImageHTTP(t, driver, location)
	call := func(body object, status int) []any {
		t.Helper()
		return items(f.post(t, "operations", "application/json", strings.NewReader(encode(body)), status)["tasks"])
	}
	image := object{"serverId": f.server, "imageId": f.id, "reference": "shop:v1"}
	batch := []object{image}
	targets := []string{f.dest, f.server}
	pull := object{"operation": "PULL", "references": []string{"shop:v1", "shop:v2"}, "targetServerIds": targets}
	f.put(t, "update users set role='VIEWER'")
	call(pull, 403)
	f.put(t, "update users set role='OPERATOR'")
	for _, invalid := range []object{
		{"operation": "PULL", "references": []string{"nginx", "docker.io/library/nginx:latest"}, "targetServerIds": targets},
		{"operation": "PULL", "references": []string{"nginx:v1"}, "targetServerIds": targets, "registryId": f.registry},
		{"operation": "PULL", "references": []string{"nginx:v1"}, "targetServerIds": []string{f.server, f.server}},
		{"operation": "DELETE", "images": batch},
		{"operation": "MIGRATE", "images": batch, "targetServerIds": targets},
		{"operation": "EXPORT", "images": batch, "destination": "SERVER_DIRECTORY", "directory": "/tmp/../test"},
		{"operation": "PUSH", "images": batch},
		{"operation": "TAG", "images": batch, "newReference": "untagged"},
		{"operation": "UNTAG", "images": []object{{"serverId": f.server, "imageId": f.id}}},
		{"operation": "CREATE_CONTAINER", "images": batch, "container": object{"name": "box", "env": []string{}, "volumes": []string{"/etc:/x"}, "ports": []string{}, "start": true}},
		{"operation": "CREATE_CONTAINER", "images": batch, "container": object{"name": "box", "env": []string{}, "volumes": []string{}, "ports": []string{}, "start": true, "privileged": true}},
	} {
		call(invalid, 400)
	}
	if f.probes.Load() != 0 {
		t.Fatal("invalid request contacted engine")
	}
	// Arm the one-shot rotation before any concurrent probes. After PULL
	// cancels its other request, that server's /info handler can still run
	// and would otherwise consume the flag intended for TAG.
	f.rotated.Store(true)
	call(object{"operation": "TAG", "images": batch, "newReference": "shop:tag"}, 409)
	f.offline.Store(true)
	call(pull, 502)
	f.offline.Store(false)
	var n int
	if err := f.q.row("select count(*) from tasks").Scan(&n); err != nil || n != 0 {
		t.Fatal("partial admission", n, err)
	}
	tasks := call(pull, 201)
	if len(tasks) != 2 {
		t.Fatal(tasks)
	}
	for _, row := range tasks {
		job := f.load(t, obj(row))
		if job.Operation != "PULL" || len(job.EngineIDs) != 2 || job.EngineIDs[f.dest] != f.dest || job.Source != nil {
			t.Fatal("pull snapshot")
		}
	}
	if err := f.q.row("select count(*) from task_targets").Scan(&n); err != nil || n != 4 {
		t.Fatal(n, err)
	}
	for _, body := range []object{
		{"operation": "MIGRATE", "images": batch, "targetServerIds": []string{f.dest}},
		{"operation": "EXPORT", "images": batch, "destination": "DOWNLOAD"},
		{"operation": "EXPORT", "images": batch, "destination": "SERVER_DIRECTORY", "directory": "~/out", "targetServerIds": []string{f.dest}},
		{"operation": "TAG", "images": batch, "newReference": "shop:v2"},
		{"operation": "UNTAG", "images": batch},
		{"operation": "PUSH", "images": []object{{"serverId": f.server, "imageId": f.id, "reference": "example.org/shop:v1"}}, "registryId": f.registry},
		{"operation": "CREATE_CONTAINER", "images": batch, "container": object{"name": "shop", "start": true, "env": []string{"TEST=private-env"}, "volumes": []string{"share:/srv:ro"}, "ports": []string{"8080:80"}}},
	} {
		task := obj(call(body, 201)[0])
		job := f.load(t, task)
		if job.Operation != body["operation"] || job.Source == nil || job.Source.ID != f.server || job.EngineIDs[f.server] != f.server || job.ImageID != f.id {
			t.Fatal("missing source snapshot", task)
		}
		switch job.Operation {
		case "MIGRATE":
			if len(job.DestinationServerIDs) != 1 || job.DestinationServerIDs[0] != f.dest || job.EngineIDs[f.dest] != f.dest {
				t.Fatal(task)
			}
		case "EXPORT":
			if job.Destination == "DOWNLOAD" && !strings.HasSuffix(field(task, "downloadUrl"), "/"+f.server) {
				t.Fatal(task)
			}
			if job.Destination == "SERVER_DIRECTORY" && (job.Directory != "~/out" || len(job.EngineIDs) != 1) {
				t.Fatal(task)
			}
		case "PUSH":
			if job.Registry == nil || job.Registry.ID != f.registry {
				t.Fatal(task)
			}
		case "CREATE_CONTAINER":
			spec := job.Container
			env, err := f.q.api.Vault.OpenConfigSource("container-env:"+f.server+":"+f.id+":shop", spec.Env)
			if err != nil || env != `["TEST=private-env"]` || len(spec.Bindings) != 1 || len(spec.Mounts) != 1 || !spec.Mounts[0].ReadOnly || !spec.Mounts[0].VolumeOptions.NoCopy {
				t.Fatal("invalid container snapshot", err)
			}
		}
	}
	preview := func() object {
		return f.post(t, "operations/delete-preview", "application/json", strings.NewReader(encode(object{"operation": "DELETE", "images": batch})), 201)
	}
	plan := preview()
	if plan["canDelete"] != true {
		t.Fatal(plan)
	}
	confirm := object{"operation": "DELETE", "images": batch, "deleteReview": plan["review"]}
	f.changed.Store(true)
	call(confirm, 409)
	f.changed.Store(false)
	for _, flag := range []*atomic.Bool{&f.moved, &f.busy} {
		flag.Store(true)
		if got := preview(); got["canDelete"] != false {
			t.Fatal(got)
		}
		call(confirm, 409)
		flag.Store(false)
	}
	f.put(t, "insert into docker_fleet_pins(engine_id,kind,name,actor,created_at) values(?,'image',?,'u',0)", f.server, f.id)
	call(confirm, 409)
	f.put(t, "delete from docker_fleet_pins")
	f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values('p','app','app','u',0,0)")
	f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at) values('s','p','web','web',0,0)")
	f.put(t, "insert into artifacts(id,project_id,service_id,artifact_type,storage_type,storage_key,server_id,image_digest,created_at) values('a','p','s','DOCKER_IMAGE','REMOTE_IMAGE','shop:v1',?,?,0)", f.server, f.id)
	call(confirm, 409)
	if got := preview(); got["canDelete"] != false || !strings.Contains(encode(got), "产物") {
		t.Fatal(got)
	}
	f.put(t, "delete from artifacts")
	m := f.load(t, obj(call(confirm, 201)[0]))
	if m.DeletionIdentity == "" || m.DeletionIdentity != obj(items(plan["items"])[0])["identity"] {
		t.Fatal("deletion evidence lost")
	}
	if err := f.q.row("select count(*) from audit_logs where action like 'image.%' and details_json not like '%private-%'").Scan(&n); err != nil || n != 10 {
		t.Fatal(n, err)
	}
}
