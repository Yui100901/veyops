package dockerinventory

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Yui100901/docker-manager/sdk/runconfig"
	"github.com/moby/moby/api/types/container"
	moby "github.com/moby/moby/client"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, letter, version string) *Reader {
	t.Helper()
	id := strings.Repeat(letter, 64)
	image := "sha256:" + id
	socket := "/run/user/101/docker.sock"
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Method != "HEAD" {
			t.Errorf("unexpected Engine write %s", r.Method)
			w.WriteHeader(405)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/_ping" {
			w.Header().Set("API-Version", version)
			fmt.Fprint(w, "OK")
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/v"+version+"/") {
			w.WriteHeader(400)
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/v"+version)
		switch p {
		case "/info":
			json.NewEncoder(w).Encode(map[string]string{"ID": letter + "-engine"})
		case "/images/json":
			json.NewEncoder(w).Encode([]any{map[string]any{"Id": image, "RepoTags": []string{"example:latest"}, "Size": 12000, "Created": 100}})
		case "/containers/json":
			json.NewEncoder(w).Encode([]any{map[string]any{"Id": id, "Image": "example:latest", "ImageID": image, "Names": []string{"/example"}, "State": "running", "Status": "Up"}})
		case "/containers/" + id + "/json":
			json.NewEncoder(w).Encode(map[string]any{"Id": id, "Image": image, "Name": "/example", "Config": map[string]any{"Image": "example:latest", "Env": []string{"ORDINARY=private-value"}, "Cmd": []string{"private-argument"}, "Labels": map[string]string{"arbitrary": "private-label"}}, "HostConfig": map[string]any{}})
		case "/images/" + image + "/json":
			json.NewEncoder(w).Encode(map[string]any{"Id": image, "Os": "linux", "Architecture": "amd64"})
		case "/images/" + image + "/history":
			fmt.Fprint(w, `[{"Id":"<missing>","Created":1,"Size":0}]`)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"gone"}`)
		}
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	d, e := Open(socket, func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "unix" || addr != socket {
			return nil, fmt.Errorf("wrong socket %s:%s", network, addr)
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", s.Listener.Addr().String())
	})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { d.Close() })
	return d
}
func TestIndependentNegotiatedEndpoints(t *testing.T) {
	a, b := fixture(t, "a", "1.45"), fixture(t, "b", "1.48")
	for i, r := range []*Reader{a, b} {
		id := strings.Repeat([]string{"a", "b"}[i], 64)
		rows, e := r.Images(t.Context())
		if e != nil || len(rows) != 1 || rows[0].ID != "sha256:"+id || rows[0].Size != "12KB" || rows[0].EngineID != id[:1]+"-engine" {
			t.Fatal(rows, e)
		}
		if _, err := r.BoundContainers(t.Context(), "different"); err == nil {
			t.Fatal("accepted a different Engine")
		}
		cs, e := r.BoundContainers(t.Context(), id[:1]+"-engine")
		if e != nil || len(cs) != 1 || cs[0].ID != id || cs[0].Name != "example" {
			t.Fatal(cs, e)
		}
		details, e := r.ImageDetail(t.Context(), rows[0].ID)
		if e != nil || details["platform"] != "linux/amd64" {
			t.Fatal(details, e)
		}
		report, e := r.Export(t.Context(), []string{id, strings.Repeat("0", 64)})
		if e != nil || len(report.Errors) != 1 || len(report.Configs) != 1 {
			t.Fatal(report, e)
		}
		body, _ := json.Marshal(report)
		for _, s := range []string{"private-value", "private-label", "private-argument"} {
			if strings.Contains(string(body), s) {
				t.Fatal("leaked platform configuration")
			}
		}
		if !strings.Contains(report.Compose, rows[0].ID) || !strings.Contains(report.Run, rows[0].ID) {
			t.Fatal("export must pin the immutable image")
		}
	}
	canceled, stop := context.WithCancel(t.Context())
	stop()
	if _, e := a.Images(canceled); e == nil {
		t.Fatal("cancellation ignored")
	}
	if _, e := b.Images(t.Context()); e != nil {
		t.Fatal(e)
	}
	if _, e := fixture(t, "c", "1.10").Images(t.Context()); e == nil {
		t.Fatal("accepted unsupported Engine version")
	}
}
func TestImageSizeUnits(t *testing.T) {
	for _, tc := range []struct {
		bytes int64
		want  string
	}{{0, "0B"}, {999, "999B"}, {1000, "1KB"}, {1_230_000, "1.23MB"}, {4_420_000_000, "4.42GB"}, {1_000_000_000_000, "1TB"}} {
		if got := size(tc.bytes); got != tc.want {
			t.Errorf("size(%d) = %s, want %s", tc.bytes, got, tc.want)
		}
	}
}
func TestSharedReverseFixture(t *testing.T) {
	b, e := os.ReadFile("testdata/inspect.json")
	if e != nil {
		t.Fatal(e)
	}
	var raw container.InspectResponse
	if e = json.Unmarshal(b, &raw); e != nil {
		t.Fatal(e)
	}
	raw.ID = strings.Repeat("a", 64)
	raw.Image = "sha256:" + strings.Repeat("b", 64)
	cli, e := runconfig.Normalize(t.Context(), sanitize(raw), runconfig.Options{PreserveVolumes: true, RedactProfile: "strict"})
	if e != nil {
		t.Fatal(e)
	}
	web, _, e := render(t.Context(), raw)
	if e != nil {
		t.Fatal(e)
	}
	cli.Command[cli.ImageArgIndex] = raw.Image
	cli.Compose.Image = raw.Image
	x, _ := json.Marshal(cli)
	y, _ := json.Marshal(web)
	if string(x) != string(y) {
		t.Fatal("shared inspect fixture differs from SDK command/compose result")
	}
}
func TestLiveInventory(t *testing.T) {
	p := os.Getenv("VEYOPS_TEST_ENGINE_SOCKET")
	if p == "" {
		t.Skip("set VEYOPS_TEST_ENGINE_SOCKET for daemon acceptance")
	}
	r, e := Open(p, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if _, e = r.Images(ctx); e != nil {
		t.Fatal(e)
	}
	info, e := r.client.Info(ctx, moby.InfoOptions{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.BoundContainers(ctx, info.Info.ID); e != nil {
		t.Fatal(e)
	}
}
