package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/google/uuid"
)

func TestAgentImageReadBoundaries(t *testing.T) {
	host := uuid.NewString()
	turn := chatTurn{mode: "READ_ONLY", page: object{"kind": "COMMAND_TARGETS", "serverIds": []any{host}}}
	if _, tools := turn.tools(); !tools[listServerImagesTool] || tools[browseRegistryTool] {
		t.Fatal(tools)
	}
	for _, args := range []object{
		{"serverId": uuid.NewString()}, {"serverId": host, "offset": 0.5}, {"serverId": host, "offset": -1.0},
		{"serverId": host, "offset": float64(1 << 53)}, {"serverId": host, "keyword": true}, {"serverId": host, "command": "extra"},
	} {
		if _, err := turn.listServerImages(&request{}, args); err == nil {
			t.Fatal("invalid inventory read", args)
		}
	}
	if _, err := turn.browseImageRegistry(&request{}, object{}); err == nil {
		t.Fatal("registry escaped command target context")
	}
	turn.page = object{"kind": "TASK"}
	if _, tools := turn.tools(); tools[listServerImagesTool] || tools[browseRegistryTool] {
		t.Fatal(tools)
	}
	turn.page = nil
	for _, args := range []object{
		{"repository": "org/app"}, {"registryId": uuid.NewString(), "repository": "../secret"},
		{"registryId": uuid.NewString(), "after": "https://elsewhere.test/"}, {"registryId": uuid.NewString(), "password": "no"},
	} {
		if _, err := turn.browseImageRegistry(&request{}, args); err == nil {
			t.Fatal("invalid registry read", args)
		}
	}
	scopes := map[string]proposalScope{"blocked": {conversationScope: conversationScope{DeniedActions: []string{listServerImagesTool}}}}
	rows := []dockerinventory.Image{{ID: "skip"}}
	for i := range 26 {
		rows = append(rows, dockerinventory.Image{ID: fmt.Sprint(i), EngineID: "private", Digests: []string{"org/app@sha256:abcd"},
			Artifacts: []object{{"projectId": "visible"}, {"projectId": "blocked"}, {"projectId": systemProject}}})
	}
	filter := turn.imageLinks(scopes, listServerImagesTool, []string{host})
	page := agentImagePage(object{"items": rows}, "  APP@  ", 0, filter)
	if page["total"] != int64(26) || page["next"] != int64(25) || len(page["items"].([]dockerinventory.Image)) != 25 || strings.Contains(encode(page), "private") || len(page["items"].([]dockerinventory.Image)[0].Artifacts) != 1 {
		t.Fatal(page)
	}
	turn.project = "other"
	page = agentImagePage(object{"items": rows}, "org", 25, filter)
	last := page["items"].([]dockerinventory.Image)
	if len(last) != 1 || last[0].ID != "25" || len(last[0].Artifacts) != 0 || page["next"] != nil {
		t.Fatal(page)
	}
}

func TestAgentImageRead(t *testing.T) {
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		q := f.q
		q.token = f.token
		f.post(t, "providers", object{"name": "provider", "model": "fixture", "baseUrl": "https://example.test/v1", "apiKey": "agent-key-test", "enabled": true, "timeoutSeconds": 10}, 201)
		var drift, unavailable atomic.Bool
		var pages atomic.Int32
		registry, host, project, hidden := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
			switch r.URL.Path {
			case "/v2/":
				w.WriteHeader(200)
			case "/v2/_catalog":
				fmt.Fprint(w, `{"repositories":["org/app"]}`)
			case "/v2/org/app/tags/list":
				pages.Add(1)
				if drift.Load() {
					if _, err := q.api.Database.Exec("update registries set cache_revision=cache_revision+1"); err != nil {
						t.Error(err)
					}
				}
				if unavailable.Load() {
					http.Error(w, "private-host", http.StatusServiceUnavailable)
					return
				}
				fmt.Fprint(w, `{"tags":["v1"]}`)
			case "/v2/org/app/manifests/v1":
				fmt.Fprint(w, `{"schemaVersion":2,"layers":[]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer remote.Close()
		q.api.RegistryTransport = remote.Client().Transport
		addr := strings.TrimPrefix(remote.URL, "https://")
		f.put(t, "insert into registries(id,name,registry_url,created_at) values(?,'test',?,0)", registry, addr)
		imageID := "sha256:" + strings.Repeat("a", 64)
		digest := "sha256:" + strings.Repeat("b", 64)
		ref := addr + "/org/app@" + digest
		for _, id := range []string{project, hidden} {
			f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,?,?,'u',1,1)", id, id, id)
			f.put(t, "insert into services(id,project_id,name,slug,runtime_name,created_at,updated_at) values(?,?,'app','app',?,0,0)", id, id, id)
			f.put(t, "insert into artifacts(id,project_id,service_id,artifact_type,storage_type,storage_key,registry_id,image_digest,created_at) values(?,?,?,'DOCKER_IMAGE','REGISTRY_IMAGE',?,?,?,1)", uuid.NewString(), id, id, ref, registry, digest)
		}
		var reads atomic.Int32
		fixture := runtimeLogFixture{engineAction: func(w http.ResponseWriter, r *http.Request, path string) bool {
			if path != "/images/json" {
				return false
			}
			switch reads.Add(1) {
			case 2:
				http.Error(w, "private-host", http.StatusInternalServerError)
				return true
			case 3:
				if _, err := q.api.Database.Exec("update servers set username='changed'"); err != nil {
					t.Error(err)
				}
			}
			if err := json.NewEncoder(w).Encode([]object{{"Id": imageID, "RepoTags": []string{"fixture/app:v1"}, "RepoDigests": []string{ref}, "Size": 11, "Created": 10}}); err != nil {
				t.Error(err)
			}
			return true
		}}
		port, fp := fixture.start(t)
		secret, err := q.api.Vault.Seal(map[string]string{"password": "private-host"})
		if err != nil {
			t.Fatal(err)
		}
		f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values('ssh','ssh','SSH_PASSWORD',?,?,?,'u',0,0)", secret.Ciphertext, secret.Nonce, secret.Tag)
		f.put(t, "insert into servers(id,name,host,port,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'fixture','127.0.0.1',?,'ops','ssh',?,0,0)", host, port, fp)
		if r := f.do("PATCH", "policies", object{"mode": "READ_ONLY", "serverIds": []string{host}, "projectIds": []string{project}}); r.Code != 200 {
			t.Fatal(r.Body.String())
		}
		f.put(t, "update users set role='VIEWER' where id='u'")
		turn, err := q.startChat(chatInput{text: "images"})
		if err != nil {
			t.Fatal(err)
		}
		call := func(id, tool string, args object, expected ...string) string {
			t.Helper()
			c := agentToolCall{ID: id}
			c.Function.Name, c.Function.Arguments = tool, encode(args)
			result, err := turn.dispatch(q, c)
			if err != nil {
				t.Fatal(id, err)
			}
			for _, s := range expected {
				if !strings.Contains(result, s) {
					t.Fatal(id, "missing", s, result)
				}
			}
			for _, s := range []string{hidden, secret.Nonce, "private-host", "credential", "engineId", "canExportArchive"} {
				if strings.Contains(result, s) {
					t.Fatal(id, "private data in receipt")
				}
			}
			return result
		}
		args := object{"serverId": host, "keyword": "  FiXtUrE  ", "offset": 0}
		first := call("inventory", listServerImagesTool, args, imageID, host, project, "fixture/app:v1", `"stale":false`)
		if call("inventory", listServerImagesTool, args) != first || reads.Load() != 1 {
			t.Fatal("duplicate Docker read")
		}
		call("stale", listServerImagesTool, args, imageID, project, `"stale":true`)
		if _, err = turn.listServerImages(q, object{"serverId": host}); err == nil {
			t.Fatal("accepted a changed Docker endpoint")
		}
		if _, err = turn.listServerImages(q, object{"serverId": uuid.NewString()}); err == nil {
			t.Fatal("host outside policy")
		}
		call("list", browseRegistryTool, object{}, registry, addr, "registryUrl")
		call("catalog", browseRegistryTool, object{"registryId": registry}, "org/app", project, "repositoryArtifacts")
		tags := object{"registryId": registry, "repository": "org/app"}
		call("tags", browseRegistryTool, tags, "v1", project, "tagDigests")
		unavailable.Store(true)
		failed := call("outage", browseRegistryTool, tags, `"available":false`, `"error":`)
		if strings.Contains(failed, "tagDigests") || strings.Contains(failed, `"v1"`) {
			t.Fatal("invalid failure receipt")
		}
		before := pages.Load()
		if before == 0 {
			t.Fatal("registry not reached")
		}
		unavailable.Store(false)
		if call("outage", browseRegistryTool, tags) != failed || pages.Load() != before {
			t.Fatal("replayed remote read")
		}
		call("recovered", browseRegistryTool, tags, "v1", "tagDigests")
		drift.Store(true)
		unavailable.Store(true)
		if _, err := turn.browseImageRegistry(q, tags); err == nil {
			t.Fatal("suppressed changed registry on failed read")
		}
		unavailable.Store(false)
		if _, err = turn.browseImageRegistry(q, tags); err == nil {
			t.Fatal("stale registry response accepted")
		}
	})
}
