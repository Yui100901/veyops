package control

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/Yui100901/veyops/internal/workspace"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type artifactFixture struct {
	q                             *request
	router                        http.Handler
	project, service, root, token string
}

func newArtifactFixture(t *testing.T, driver, loc string) *artifactFixture {
	t.Helper()
	db, err := store.Open(t.Context(), driver, loc, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err = db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	a := New(db, false)
	a.Vault, err = secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	a.Register(router, map[string]bool{"settings": true}, "test")
	f := &artifactFixture{q: a.recoveryRequest(t.Context()), router: router, project: uuid.NewString(), service: uuid.NewString(), root: t.TempDir(), token: randomHex(32)}
	t.Setenv("DATA_DIR", f.root)
	f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at) values('u','admin','x','ADMIN',0,0)")
	f.put(t, "insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,0)", tokenHash(f.token), now()+900000)
	f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'test','test','u',0,0)", f.project)
	f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'test','test',0,0)", f.service, f.project)
	return f
}
func (f *artifactFixture) put(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.q.exec(sql, args...); err != nil {
		t.Fatal(err)
	}
}
func (f *artifactFixture) post(t *testing.T, path string, body object, code int) object {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), "POST", prefix+path, strings.NewReader(encode(body)))
	req.AddCookie(&http.Cookie{Name: "veyops_session", Value: f.token})
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	if w.Code != code || strings.Contains(w.Body.String(), "ownerToken") || strings.Contains(w.Body.String(), "hostKeyFingerprint") {
		t.Fatalf("%s got %d want %d: %s", path, w.Code, code, w.Body.String())
	}
	var result struct{ Data object }
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result.Data
}
func (f *artifactFixture) check(t *testing.T, id, status string) {
	t.Helper()
	out := f.post(t, "artifacts/"+id+"/check-selection", object{"projectId": f.project, "serverIds": []string{}}, 201)
	if out["status"] != status {
		t.Fatalf("check %s expected %s got %v", id, status, out)
	}
}

func TestArtifactVerification(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := newArtifactFixture(t, driver, loc)
		logical, first, second := uuid.NewString(), uuid.NewString(), uuid.NewString()
		dir := filepath.Join(f.root, "artifacts")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		data := []byte("archive-v1")
		sha := fmt.Sprintf("%x", sha256.Sum256(data))
		key := uuid.NewString() + ".tar.gz"
		file := filepath.Join(dir, key)
		for _, id := range []string{first, second} {
			f.put(t, `insert into artifacts(id,logical_artifact_id,project_id,service_id,artifact_type,storage_type,storage_key,checksum,size_bytes,created_at)
     values(?,?,?,?,'FILE','LOCAL_FILE',?,?,?,0)`, id, logical, f.project, f.service, key, sha, len(data))
		}
		pick := "artifacts/" + first + "/check-selection"
		verify := "artifacts/" + logical + "/verify"
		f.check(t, first, "MISSING")
		f.post(t, pick, object{"projectId": f.project}, 400)
		f.post(t, verify, object{"instanceIds": []string{second, second}}, 400)
		f.post(t, verify, object{"instanceIds": []string{first, uuid.NewString()}}, 400)
		f.put(t, "update users set role='VIEWER'")
		f.post(t, pick, object{"projectId": f.project, "serverIds": []string{}}, 403)
		f.post(t, verify, object{}, 403)
		f.put(t, "update users set role='ADMIN'")
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		f.check(t, first, "AVAILABLE")
		other := f.post(t, pick, object{"projectId": uuid.NewString(), "serverIds": []string{}}, 201)
		if other["status"] != "MISSING" {
			t.Fatal(other)
		}
		unknown := f.post(t, pick, object{"projectId": f.project, "serverIds": []string{uuid.NewString()}}, 201)
		if unknown["status"] != "UNVERIFIABLE" {
			t.Fatal(unknown)
		}
		out := f.post(t, verify, object{"instanceIds": []string{first}}, 201)
		status := func(o object, id string) any {
			return findObject(items(o["instances"]), "instanceId", id)["verificationStatus"]
		}
		if out["artifactId"] != logical || status(out, first) != "AVAILABLE" || status(out, second) != "NOT_CHECKED" {
			t.Fatal(out)
		}
		if err := os.WriteFile(file, []byte("archive-v2"), 0600); err != nil {
			t.Fatal(err)
		}
		f.check(t, first, "CHANGED")
		out = f.post(t, verify, object{}, 201)
		if status(out, first) != "CHANGED" || status(out, second) != "CHANGED" {
			t.Fatal(out)
		}
		var n int
		if err := f.q.row("select count(*) from audit_logs where action='artifact.verify' and user_id='u'").Scan(&n); err != nil || n != 3 {
			t.Fatal(n, err)
		}
		if err := os.Rename(file, file+".away"); err != nil {
			t.Fatal(err)
		}
		f.check(t, first, "MISSING")
		if err := os.Symlink(file+".away", file); err == nil {
			f.check(t, first, "CHANGED")
		}
		f.put(t, "update artifacts set lifecycle_state='DELETED' where id=?", first)
		f.check(t, first, "MISSING")
		testArtifactDirectory(t, f)
		testArtifactRegistry(t, f)
	})
}

func testArtifactDirectory(t *testing.T, f *artifactFixture) {
	id, slot := uuid.NewString(), uuid.NewString()
	base, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "artifact-objects", slot)
	payload := filepath.Join(dir, "payload")
	if err = os.MkdirAll(payload, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(payload, "index.html"), "v1")
	digest, err := workspace.Directory(t.Context(), payload, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	owner := f.q.api.Vault.ArtifactOwner("manager", slot)
	write(filepath.Join(dir, ".owner"), owner)
	write(filepath.Join(dir, ".digest"), digest.SHA256+":2")
	p := object{"kind": "DIRECTORY", "location": "BUILDER_PATH", "builderId": "manager", "ownerToken": owner, "path": payload, "sizeBytes": 2, "sha256": digest.SHA256}
	f.put(t, `insert into artifacts(id,project_id,service_id,artifact_type,artifact_kind,storage_type,storage_key,physical_json,created_at)
 values(?,?,?,'FILE','DIRECTORY','LOCAL_FILE','dir',?,0)`, id, f.project, f.service, encode(p))
	f.check(t, id, "AVAILABLE")
	write(filepath.Join(payload, "index.html"), "v2")
	f.check(t, id, "CHANGED")
	write(filepath.Join(payload, "index.html"), "v1")
	write(filepath.Join(dir, ".owner"), "changed")
	f.check(t, id, "CHANGED")
	write(filepath.Join(dir, ".owner"), owner)
	if err = os.Rename(payload, payload+".away"); err != nil {
		t.Fatal(err)
	}
	f.check(t, id, "MISSING")
	p["path"] = payload + ".away"
	f.put(t, "update artifacts set physical_json=? where id=?", encode(p), id)
	f.check(t, id, "CHANGED")
}

func testArtifactRegistry(t *testing.T, f *artifactFixture) {
	reg, id := uuid.NewString(), uuid.NewString()
	const manifest = `{"schemaVersion":2,"layers":[]}`
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifest)))
	var response atomic.Int32
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/team/repo/manifests/"+digest || r.Method != "GET" {
			t.Error(r.URL.Path)
			w.WriteHeader(500)
			return
		}
		switch status := response.Load(); status {
		case 0:
			fmt.Fprint(w, manifest)
		case 1:
			fmt.Fprint(w, manifest+" ")
		case 2:
			if _, err := f.q.exec("update artifacts set pinned_at=1,pruned_at=1 where id=?", id); err != nil {
				t.Error(err)
			}
			fmt.Fprint(w, manifest)
		default:
			w.WriteHeader(int(status))
		}
	}))
	defer fixture.Close()
	f.q.api.RegistryTransport = fixture.Client().Transport
	host := strings.TrimPrefix(fixture.URL, "https://")
	f.put(t, "insert into registries(id,name,registry_url,created_at) values(?,'registry',?,0)", reg, host)
	p := object{"kind": "DOCKER_IMAGE", "location": "REGISTRY", "registryId": reg, "imageReference": host + "/team/repo@" + digest, "digest": digest}
	f.put(t, `insert into artifacts(id,project_id,service_id,artifact_type,artifact_kind,storage_type,storage_key,registry_id,physical_json,created_at)
 values(?,?,?,'DOCKER_IMAGE','DOCKER_IMAGE','REGISTRY_IMAGE','image',?,?,0)`, id, f.project, f.service, reg, encode(p))
	f.check(t, id, "AVAILABLE")
	response.Store(1)
	f.check(t, id, "CHANGED")
	response.Store(404)
	f.check(t, id, "MISSING")
	response.Store(403)
	f.check(t, id, "UNVERIFIABLE")
	response.Store(2)
	f.post(t, "artifacts/"+id+"/verify", object{}, 409)
	var n int
	if err := f.q.row("select count(*) from artifacts where id=? and verified_at is not null", id).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
