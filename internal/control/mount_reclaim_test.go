package control

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func (f *artifactFixture) reclaimHost(t *testing.T, action func(ssh.Channel, string) bool) (string, string) {
	t.Helper()
	port, fp := (&runtimeLogFixture{unitAction: action}).start(t)
	return f.registerCleanupHost(t, port, fp)
}
func (f *artifactFixture) registerCleanupHost(t *testing.T, port int, fp string) (string, string) {
	t.Helper()
	cred, err := f.q.api.Vault.Seal(map[string]string{"password": "private-host"})
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values('ssh','key','SSH_PASSWORD',?,?,?,'u',0,0)", cred.Ciphertext, cred.Nonce, cred.Tag)
	id := uuid.NewString()
	f.put(t, "insert into servers(id,name,host,port,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'builder','127.0.0.1',?,'ops','ssh',?,0,0)", id, port, fp)
	return id, fp
}

func TestMountReclamation(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newArtifactFixture(t, driver, location)
		router := chi.NewRouter()
		f.q.api.Register(router, map[string]bool{"mount-directories": true}, "test")
		f.router = router
		id, peer := uuid.NewString(), uuid.NewString()
		var calls atomic.Int32
		var pin, change atomic.Bool
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte("foo")))
		server, fp := f.reclaimHost(t, func(ch ssh.Channel, cmd string) bool {
			if cmd != "bash -s" {
				return false
			}
			script, err := io.ReadAll(ch)
			if err != nil || !strings.Contains(string(script), id) || !strings.Contains(string(script), "sha256sum") {
				t.Error("unsafe probe", err)
			}
			calls.Add(1)
			if pin.Load() {
				if _, err := f.q.exec("update artifacts set pinned_at=1 where id=?", id); err != nil {
					t.Error(err)
				}
			}
			n := 3
			if change.Load() {
				n++
			}
			fmt.Fprintf(ch, "%s:%d", digest, n)
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
			return true
		})
		path := "/home/ops/.veyops/artifacts/" + id + "/payload"
		p := object{"serverId": server, "location": "SERVER_PATH", "hostKeyFingerprint": fp, "kind": "FILE", "owner": "MANAGED", "path": path, "sizeBytes": 3, "sha256": digest, "ownerToken": f.q.api.Vault.ArtifactOwner(server, id)}
		insert := func(instance string) {
			f.put(t, `insert into artifacts(id,project_id,service_id,artifact_type,artifact_kind,storage_type,storage_key,server_id,physical_json,physical_key,created_at)
   values(?,?,?,'FILE','FILE','REMOTE_FILE',?,?,?,'shared',0)`, instance, f.project, f.service, path, server, encode(p))
		}
		insert(id)
		route := "monitoring/servers/" + server + "/capacity/reclaim-check"
		check := func(mount string, ids []string, want int, state string) {
			t.Helper()
			req := httptest.NewRequestWithContext(t.Context(), "POST", prefix+route, strings.NewReader(encode(object{"mount": mount, "instances": ids})))
			req.AddCookie(&http.Cookie{Name: "veyops_session", Value: f.token})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != want || strings.Contains(w.Body.String(), "ownerToken") {
				t.Fatalf("%d want %d %s", w.Code, want, w.Body.String())
			}
			if want != 201 {
				return
			}
			var result struct{ Data []reclaimCheck }
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if state == "" && len(result.Data) != 0 || state != "" && (len(result.Data) != 1 || result.Data[0] != (reclaimCheck{ID: id, Path: path, Size: 3, State: state})) {
				t.Fatalf("got %+v want %s", result, state)
			}
		}
		ids := []string{id}
		check("/home/../", ids, 400, "")
		check("/", []string{id, id}, 400, "")
		check("/other", ids, 201, "")
		check("/", ids, 201, "AVAILABLE")
		change.Store(true)
		check("/home", ids, 201, "CHANGED")
		pin.Store(true)
		check("/", ids, 409, "")
		check("/", ids, 201, "PROTECTED")
		if calls.Load() != 3 {
			t.Fatal("unexpected verification count", calls.Load())
		}
		insert(peer)
		check("/", ids, 201, "")
		f.put(t, "update users set role='VIEWER' where id='u'")
		check("/", ids, 403, "")
	})
}
