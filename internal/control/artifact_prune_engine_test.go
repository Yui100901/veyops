package control

import (
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestArtifactPruneEngine(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newArtifactFixture(t, driver, location)
		id := "sha256:" + strings.Repeat("a", 64)
		ref := "veyops-build/" + uuid.NewString() + ":" + strings.Repeat("a", 40) + "-" + uuid.NewString()
		var shared, inUse atomic.Bool
		var removes atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("API-Version", "1.48")
			w.Header().Set("Content-Type", "application/json")
			switch strings.TrimPrefix(r.URL.Path, "/v1.48") {
			case "/_ping":
				fmt.Fprint(w, "OK")
			case "/info":
				fmt.Fprint(w, `{"ID":"one"}`)
			case "/images/" + id + "/json":
				if removes.Load() > 0 {
					w.WriteHeader(404)
					fmt.Fprint(w, `{"message":"not found"}`)
					return
				}
				tags := []string{ref}
				if shared.Load() {
					tags = append(tags, "kept:v1")
				}
				json.NewEncoder(w).Encode(object{"Id": id, "Os": "linux", "Architecture": "amd64", "RepoTags": tags})
			case "/containers/json":
				if inUse.Load() {
					fmt.Fprint(w, `[{"Id":"container"}]`)
				} else {
					fmt.Fprint(w, "[]")
				}
			case "/images/" + id:
				if r.Method != "DELETE" || r.URL.Query().Get("force") == "1" || r.URL.Query().Get("noprune") != "1" {
					t.Error("invalid removal", r.Method, r.URL)
				}
				removes.Add(1)
				fmt.Fprint(w, "[]")
			default:
				t.Error("unexpected Docker API", r.URL)
				http.NotFound(w, r)
			}
		}))
		port, fp := (&runtimeLogFixture{}).forwardEngine(t, srv)
		server, _ := f.registerCleanupHost(t, port, fp)
		hosts, err := f.q.sshTargets([]string{server})
		if err != nil {
			t.Fatal(err)
		}
		p := object{"serverId": server, "hostKeyFingerprint": fp, "kind": "DOCKER_IMAGE", "location": "DOCKER_ENGINE", "owner": "MANAGED", "imageId": id, "imageReference": ref, "platform": "linux/amd64", "engineId": "one"}
		check := func(status string) {
			t.Helper()
			out := f.q.removeArtifactImage(artifactEvidence{Physical: p, Host: hosts[0]}, func() error { return nil })
			if out.status != status {
				t.Fatal(out)
			}
		}
		shared.Store(true)
		check("RETAINED")
		shared.Store(false)
		inUse.Store(true)
		check("RETAINED")
		inUse.Store(false)
		f.put(t, "insert into docker_fleet_pins(engine_id,kind,name,actor,created_at) values('one','image',?,'u',1)", id)
		check("RETAINED")
		f.put(t, "delete from docker_fleet_pins where engine_id='one' and name=?", id)
		if removes.Load() != 0 {
			t.Fatal("protected image deleted")
		}
		check("DELETED")
		check("DELETED")
		if removes.Load() != 1 {
			t.Fatal("duplicate delete", removes.Load())
		}
	})
}
