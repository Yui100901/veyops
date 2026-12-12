package deliveryexec

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	moby "github.com/moby/moby/client"
)

func TestReadRuntimeRejectsChangedEvidence(t *testing.T) {
	id := strings.Repeat("a", 64)
	image := "sha256:" + strings.Repeat("b", 64)
	for _, mode := range []string{"stable", "replaced", "new-daemon", "foreign", "oneoff", "standalone"} {
		t.Run(mode, func(t *testing.T) {
			requests, infos := 0, 0
			project := "app.web"
			req := RuntimeRequest{Project: project, EngineID: "engine", Standalone: mode == "standalone", Expected: []string{image}}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				p := strings.TrimPrefix(r.URL.Path, "/v1.49")
				var out any
				switch p {
				case "/info":
					infos++
					engine := "engine"
					if infos > 1 && mode == "new-daemon" {
						engine = "other"
					}
					out = map[string]string{"ID": engine}
				case "/containers/json":
					requests++
					if mode == "standalone" && !strings.Contains(r.URL.Query().Get("filters"), `^/app\\.web$`) {
						t.Errorf("missing exact name filter: %s", r.URL.Query().Get("filters"))
					}
					out = []map[string]string{{"Id": id}}
					if mode == "replaced" && requests > 1 {
						out = []any{}
					}
				case "/containers/" + id + "/json":
					l := map[string]string{projectLabel: project, serviceLabel: "web", "com.docker.compose.oneoff": "False"}
					if mode == "foreign" {
						l[projectLabel] = "other"
					}
					if mode == "oneoff" {
						l["com.docker.compose.oneoff"] = "True"
					}
					out = map[string]any{"Id": id, "Name": "/" + project, "Image": image, "Config": map[string]any{"Image": "demo:latest", "Labels": l}, "State": map[string]any{"Running": true}}
				case "/images/" + image + "/json":
					out = map[string]string{"Id": image, "Os": "linux", "Architecture": "arm64", "Variant": "v8"}
				default:
					t.Errorf("unexpected request %s", p)
					w.WriteHeader(400)
					return
				}
				json.NewEncoder(w).Encode(out)
			}))
			defer server.Close()
			c, err := moby.New(moby.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), moby.WithAPIVersion("1.49"))
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			result, err := ReadRuntime(t.Context(), c, req)
			if mode == "replaced" || mode == "new-daemon" || mode == "foreign" {
				if err == nil || result != nil {
					t.Fatal("inconsistent evidence accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "oneoff" {
				if len(result.Replicas) != 0 {
					t.Fatal("one-off job counted as a release replica")
				}
				return
			}
			if len(result.Replicas) != 1 || result.Replicas[0].ImageID != image || result.Platforms[image] != "linux/arm64/v8" {
				t.Fatalf("invalid evidence: %+v", result)
			}
		})
	}
}

func TestLiveReleaseRuntime(t *testing.T) {
	socket := os.Getenv("VEYOPS_TEST_ENGINE_SOCKET")
	if socket == "" {
		t.Skip("requires a local Docker Engine")
	}
	c, err := dockerendpoint.Open(socket, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	info, err := c.Info(ctx, moby.InfoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	image := "busybox:1.36.1"
	im, err := c.ImageInspect(ctx, image)
	if err != nil {
		t.Fatal(err)
	}
	project := "veyops-version-" + uuid.NewString()
	created, err := c.ContainerCreate(ctx, moby.ContainerCreateOptions{Name: project, Config: &container.Config{Image: image, Cmd: []string{"sleep", "60"}, Labels: map[string]string{projectLabel: project, serviceLabel: "web", "com.docker.compose.oneoff": "False"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if _, err := c.ContainerRemove(clean, created.ID, moby.ContainerRemoveOptions{Force: true}); err != nil {
			t.Error(err)
		}
	}()
	if _, err = c.ContainerStart(ctx, created.ID, moby.ContainerStartOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, standalone := range []bool{false, true} {
		e, err := ReadRuntime(ctx, c, RuntimeRequest{Project: project, EngineID: info.Info.ID, Standalone: standalone, Expected: []string{im.ID}})
		if err != nil {
			t.Fatal(err)
		}
		if len(e.Replicas) != 1 || e.Replicas[0].Name != project || e.Replicas[0].ImageID != im.ID || e.Platforms[im.ID] == "" {
			t.Fatalf("unexpected live evidence: %+v", e)
		}
	}
}
