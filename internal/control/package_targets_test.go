package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/Yui100901/docker-manager/sdk/engine"
	"github.com/Yui100901/docker-manager/sdk/restore"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

func TestLivePackageTargetNames(t *testing.T) {
	if os.Getenv("TEST_DOCKER_CLASSIC_PAIR") == "" {
		t.Skip("requires two isolated Docker Engines")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	open := func(key string) *client.Client {
		path := os.Getenv(key)
		if path == "" {
			t.Fatalf("%s must name a test socket", key)
		}
		c, err := engine.New(engine.Options{Host: "unix://" + path})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	a, b := open("TEST_DOCKER_SOURCE_SOCKET"), open("TEST_DOCKER_SOCKET")
	name := "veyops-media-" + uuid.NewString()
	_, err := a.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := a.VolumeRemove(ctx, name, client.VolumeRemoveOptions{}); err != nil {
			t.Error(err)
		}
	}()
	stopped, err := a.ContainerCreate(ctx, client.ContainerCreateOptions{Name: name, Config: &container.Config{Image: os.Getenv("TEST_DOCKER_IMAGE")}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := a.ContainerRemove(ctx, stopped.ID, client.ContainerRemoveOptions{}); err != nil {
			t.Error(err)
		}
	}()
	network, err := a.NetworkCreate(ctx, name, client.NetworkCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := a.NetworkRemove(ctx, network.ID, client.NetworkRemoveOptions{}); err != nil {
			t.Error(err)
		}
	}()
	names := []packageTargetName{{"container", name}, {"volume", name}, {"network", name}}
	for _, endpoint := range []struct {
		c       *client.Client
		present bool
	}{{a, true}, {b, false}} {
		report, err := inspectPackageNames(ctx, endpoint.c, names, nil)
		if err != nil {
			t.Fatal(err)
		}
		checks := report["resources"].([]packageNameCheck)
		for i, check := range checks {
			if check.packageTargetName != names[i] || check.Present != endpoint.present {
				t.Fatalf("unexpected result on %s: %#v", report["engineId"], check)
			}
		}
	}
}

func TestLiveDMMediaTransfer(t *testing.T) {
	if os.Getenv("TEST_DOCKER_CLASSIC_PAIR") == "" {
		t.Skip("requires two isolated Docker Engines")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	source, target := "unix://"+os.Getenv("TEST_DOCKER_SOURCE_SOCKET"), "unix://"+os.Getenv("TEST_DOCKER_SOCKET")
	cli := func(endpoint string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "docker", append([]string{"--host", endpoint}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %s (%v)", args[0], out, err)
		}
		return strings.TrimSpace(string(out))
	}
	open := func(endpoint string) *client.Client {
		t.Helper()
		c, err := engine.New(engine.Options{Host: endpoint})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	a, b := open(source), open(target)
	name := "veyops-dm-" + uuid.NewString()
	tag, vol, net := name+":test", name+"-vol", name+"-net"
	cli(source, "image", "tag", os.Getenv("TEST_DOCKER_IMAGE"), tag)
	defer cli(source, "image", "rm", tag)
	cli(source, "volume", "create", vol)
	defer cli(source, "volume", "rm", vol)
	cli(source, "network", "create", net)
	defer cli(source, "network", "rm", net)
	cli(source, "run", "--name", name, "--network", net, "-v", vol+":/data", tag, "sh", "-c", "echo dm-source-only > /data/marker")
	defer cli(source, "rm", name)
	dir := t.TempDir()
	media, err := bundle.Capture(ctx, a, []string{name}, filepath.Join(dir, "workload.tar.gz"), bundle.CaptureOptions{StagingDir: dir, MaxBytes: 64 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if file := os.Getenv("TEST_DM_PLATFORM_MEDIA"); file != "" {
		data, err := os.ReadFile(media)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(data); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	report, err := previewMedia(ctx, media, nil, 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	rows := report["containers"].([]object)
	if len(rows) != 1 || rows[0]["name"] != name || rows[0]["image"] != tag || !slices.Contains(rows[0]["networks"].([]string), net) || !slices.Contains(rows[0]["volumes"].([]string), vol) || len(report["volumePayloads"].([]string)) != 0 {
		t.Fatalf("unexpected media preview: %+v", report)
	}
	names := []packageTargetName{{"container", name}, {"volume", vol}, {"network", net}}
	checkPresence := func(present bool) {
		t.Helper()
		snapshot, err := inspectPackageNames(ctx, b, names, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range snapshot["resources"].([]packageNameCheck) {
			if r.Present != present {
				t.Fatalf("unexpected target presence: %+v", r)
			}
		}
	}
	checkPresence(false)
	archive, err := bundle.Open(ctx, media, bundle.OpenOptions{MaxExpandedBytes: 64 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	dst := restore.NewEngine(b)
	opts := restore.Options{Source: media, Endpoint: target, NoStart: true}
	prepared, err := restore.Prepare(ctx, dst, archive, opts)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := restore.Apply(ctx, dst, prepared)
	if err != nil || receipt.Outcome != restore.Committed {
		t.Fatalf("restore: %+v %v", receipt, err)
	}
	defer cli(target, "image", "rm", tag)
	defer cli(target, "network", "rm", net)
	defer cli(target, "volume", "rm", vol)
	defer cli(target, "rm", name)
	// The receipt is an append-only sequence of intentions and observations.
	verified := map[string]bool{}
	for _, item := range receipt.Items {
		if item.Outcome != restore.Committed {
			continue
		}
		evidence, err := restore.Reconcile(ctx, dst, item)
		if err != nil || !evidence.Exists || !evidence.Matches {
			t.Fatalf("restore evidence for %s: %+v %v", item.Kind, evidence, err)
		}
		verified[item.Kind] = true
	}
	for _, kind := range []string{"image", "volume", "network", "container"} {
		if !verified[kind] {
			t.Fatalf("missing committed receipt for %s", kind)
		}
	}
	checkPresence(true)
	if cli(source, "inspect", "-f", "{{.Image}}", name) != cli(target, "inspect", "-f", "{{.Image}}", name) {
		t.Fatal("image config changed")
	}
	if !strings.Contains(cli(target, "inspect", "-f", "{{json .NetworkSettings.Networks}}", name), net) {
		t.Fatal("missing restored network")
	}
	if cli(source, "run", "--rm", "--network", "none", "-v", vol+":/data:ro", tag, "cat", "/data/marker") != "dm-source-only" {
		t.Fatal("source marker changed")
	}
	cli(target, "run", "--rm", "--network", "none", "-v", vol+":/data:ro", tag, "test", "!", "-e", "/data/marker")
	if _, err = restore.Prepare(ctx, dst, archive, opts); err == nil {
		t.Fatal("accepted existing destination container")
	}
}

func TestPackageTargetChecks(t *testing.T) {
	for _, mode := range []string{"stable", "denied", "partial", "changed engine"} {
		t.Run(mode, func(t *testing.T) {
			var infoCalls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					t.Errorf("unexpected write %s", r.Method)
				}
				w.Header().Set("Content-Type", "application/json")
				switch strings.TrimPrefix(r.URL.Path, "/v1.49") {
				case "/_ping":
					w.Header().Set("API-Version", "1.49")
				case "/info":
					if infoCalls.Add(1) == 2 && mode == "changed engine" {
						fmt.Fprint(w, `{"ID":"other"}`)
					} else {
						fmt.Fprint(w, `{"ID":"first"}`)
					}
				case "/containers/json":
					if r.URL.Query().Get("all") != "1" {
						t.Error("stopped containers omitted")
					}
					fmt.Fprint(w, `[{"Id":"abc123","Names":["/orders"],"State":"exited"},{"Names":["/web"],"Ports":[{"IP":"0.0.0.0","PublicPort":8080,"PrivatePort":80,"Type":"tcp"},{"IP":"::1","PublicPort":5353,"PrivatePort":53,"Type":"udp"}]}]`)
				case "/networks":
					fmt.Fprint(w, `[{"Name":"private"}]`)
				case "/volumes":
					if mode == "denied" {
						http.Error(w, `{"message":"denied"}`, 403)
					} else if mode == "partial" {
						fmt.Fprint(w, `{"Volumes":[],"Warnings":["driver unavailable"]}`)
					} else {
						fmt.Fprint(w, `{"Volumes":[{"Name":"orders"}]}`)
					}
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer s.Close()
			c, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(s.URL, "http://")), client.WithAPIVersion("1.49"))
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			names := []packageTargetName{{"container", "orders"}, {"container", "abc123"}, {"volume", "orders"}, {"volume", "absent"}, {"network", "private"}, {"network", "priva"}, {"port", "127.0.0.1:8079-8081/tcp"}, {"port", "[::1]:8080/tcp"}, {"port", "*:5353/udp"}, {"port", "*:5353/tcp"}}
			report, err := inspectPackageNames(t.Context(), c, names, nil)
			if mode != "stable" {
				if err == nil || report != nil {
					t.Fatalf("expected an inconclusive check, got %v (%v)", report, err)
				}
				return
			}
			if err != nil || report["engineId"] != "first" {
				t.Fatal(report, err)
			}
			checks := report["resources"].([]packageNameCheck)
			for i, want := range []bool{true, false, true, false, true, false, true, false, true, false} {
				if checks[i].packageTargetName != names[i] || checks[i].Present != want {
					t.Fatalf("unexpected check: %#v", checks[i])
				}
			}
		})
	}
}

func TestPackageTargetNames(t *testing.T) {
	volume := map[string]any{"kind": "volume", "name": "data"}
	for _, rows := range [][]any{
		nil, {volume, volume}, make([]any, 257),
		{map[string]any{"kind": "container", "name": "../invalid"}},
		{map[string]any{"kind": "volume", "name": "a"}},
		{map[string]any{"kind": "bind", "name": "data"}},
		{map[string]any{"kind": "port", "name": "*:65536/tcp"}},
		{map[string]any{"kind": "port", "name": "*:43-42/udp"}},
		{map[string]any{"kind": "port", "name": "localhost:80/tcp"}},
	} {
		if _, err := packageTargetNames(object{"resources": rows}); err == nil {
			t.Fatal("accepted invalid target list")
		}
	}
	if _, err := packageTargetNames(object{"resources": []any{volume, map[string]any{"kind": "container", "name": "data"}}}); err != nil {
		t.Fatal(err)
	}
}

func TestPackageDirectoryProbe(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the remote directory probe requires Linux O_PATH")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "empty")
	file := filepath.Join(root, "marker")
	link := filepath.Join(root, "alias")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("marker"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	paths := []string{dir, root, file, link, filepath.Join(link, "child"), filepath.Join(root, "missing"), root + "/../untrusted"}
	args, err := json.Marshal(paths)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "python3", "-I", "-S", "-c", packagePathsScript)
	cmd.Stdin = strings.NewReader(string(args))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"EMPTY", "NONEMPTY", "FILE", "UNSAFE", "UNSAFE", "MISSING", "UNSAFE"}) {
		t.Fatal(got)
	}
}
