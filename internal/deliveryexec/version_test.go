package deliveryexec

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	moby "github.com/moby/moby/client"
)

func TestRecordedVersionPins(t *testing.T) {
	project, service, env := uuid.NewString(), uuid.NewString(), uuid.NewString()
	root := "/srv/orders"
	expected := ComposeProject(project, service, root)
	id := "sha256:" + strings.Repeat("a", 64)
	changed := "sha256:" + strings.Repeat("b", 64)
	snapshot := map[string]any{"definition": map[string]string{"artifactType": "DOCKER_IMAGE", "deployPath": root}, "graphDeployment": map[string]string{"method": "COMPOSE", "composeProject": expected}, "projectId": project, "serviceId": service, "environmentId": env}
	raw, _ := json.Marshal(snapshot)
	compose, _ := json.Marshal(map[string]any{"composeProject": expected, "dockerEngineId": "engine", "imageReference": "repo/site:latest", "imageId": id, "runtimeImages": []any{map[string]string{"imageId": id, "service": "web", "platform": "linux/amd64"}}})
	v := RecordedVersion(project, service, env, root, string(raw), string(compose))
	if v.Expected() != id || v.Runtime.EngineID != "engine" {
		t.Fatal(v)
	}
	if RecordedVersion(project, service, env, "/srv/other", string(raw), string(compose)).Expected() != "" {
		t.Fatal("wrong path accepted")
	}
	if RecordedVersion(project, service, uuid.NewString(), root, string(raw), string(compose)).Expected() != "" {
		t.Fatal("cross-environment evidence")
	}
	for _, tt := range []struct{ id, platform, want string }{{id, "linux/amd64", "MATCH"}, {id, "linux/arm64", "UNKNOWN"}, {changed, "linux/amd64", "DRIFT"}, {changed, "linux/arm64", "UNKNOWN"}, {changed, "", "UNKNOWN"}} {
		r := v.CompareRuntime(&RuntimeEvidence{Replicas: []Replica{{Name: "site", Service: "web", ImageID: tt.id, Reference: "repo/site:latest"}}, Platforms: map[string]string{tt.id: tt.platform}})
		if r.Status != tt.want || r.Replicas[0].Status != tt.want {
			t.Fatalf("%v -> %+v", tt, r)
		}
	}
	if v.CompareRuntime(&RuntimeEvidence{}).Status != "DRIFT" || v.CompareRuntime(nil).Status != "UNKNOWN" {
		t.Fatal("unreachable engine mistaken for missing container")
	}
	for _, dir := range []string{"/srv", "/srv/x/..", "/var/www/.", root + "/../app", "/etc/config"} {
		if ReleaseRoot(dir) != "" {
			t.Fatal("unsafe release directory", dir)
		}
	}
	named := NamedContainerProof("service", "engine", "pin", id, "linux/amd64")
	if !named.Runtime.Standalone || named.Expected() != id || named.HostFingerprint != "pin" {
		t.Fatal(named)
	}
}

func TestProjectReleaseVerification(t *testing.T) {
	id := strings.Repeat("e", 64)
	image := "sha256:" + strings.Repeat("c", 64)
	for _, mode := range []string{"match", "replaced", "foreign-dir", "wrong-daemon", "failed", "exited", "wrong-image"} {
		t.Run(mode, func(t *testing.T) {
			members := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method != "GET" {
					t.Errorf("unexpected write %s", r.Method)
				}
				var result any
				switch strings.TrimPrefix(r.URL.Path, "/v1.49") {
				case "/info":
					engine := "engine"
					if mode == "wrong-daemon" {
						engine = "other"
					}
					result = map[string]string{"ID": engine}
				case "/containers/json":
					members++
					result = []map[string]string{{"Id": id}}
					if members == 2 && mode == "replaced" {
						result = []any{}
					}
				case "/containers/" + id + "/json":
					labels := map[string]string{projectLabel: "project", "com.docker.compose.oneoff": "False", "com.docker.compose.project.working_dir": "/srv/app/releases/demo"}
					if mode == "foreign-dir" {
						labels["com.docker.compose.project.working_dir"] = "/other"
					}
					state := map[string]any{"Status": "running"}
					if mode == "failed" || mode == "exited" {
						state["Status"] = "exited"
					}
					if mode == "failed" {
						state["ExitCode"] = 1
					}
					pin := image
					if mode == "wrong-image" {
						pin = "sha256:" + strings.Repeat("d", 64)
					}
					result = map[string]any{"Id": id, "Image": pin, "Config": map[string]any{"Labels": labels}, "State": state}
				default:
					t.Errorf("unexpected call %s", r.URL.Path)
					w.WriteHeader(400)
					return
				}
				json.NewEncoder(w).Encode(result)
			}))
			defer server.Close()
			client, err := moby.New(moby.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), moby.WithAPIVersion("1.49"))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			err = CheckProjectRelease(t.Context(), client, "project", "/srv/app/releases/demo", ComposeVersion{ComposeProject: "project", DockerEngineID: "engine", ImagePin: ImagePin{ImageID: image}})
			if (err == nil) != (mode == "match" || mode == "exited") {
				t.Fatalf("%s: %v", mode, err)
			}
		})
	}
}
