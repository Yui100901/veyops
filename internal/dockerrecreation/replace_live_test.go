package dockerrecreation

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/docker-manager/sdk/engine"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

func TestLiveReplacement(t *testing.T) {
	socket := os.Getenv("VEYOPS_TEST_RECOVERY_SOCKET")
	if socket == "" {
		t.Skip("isolated Engine required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	c, e := engine.New(engine.Options{Host: "unix://" + socket})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	d := New(c)
	img := os.Getenv("TEST_DOCKER_IMAGE")
	if img == "" {
		img = "busybox:1.36.1"
	}
	for _, mode := range []string{"stopped", "running", "interrupted", "unhealthy"} {
		t.Run(mode, func(t *testing.T) {
			id := uuid.NewString()
			name := "veyops-replace-test-" + id
			net, e := c.NetworkCreate(ctx, name, client.NetworkCreateOptions{})
			if e != nil {
				t.Fatal(e)
			}
			defer c.NetworkRemove(ctx, net.ID, client.NetworkRemoveOptions{})
			cfg := &container.Config{Image: img, Cmd: []string{"sleep", "120"}, Env: []string{"TEST_PASSWORD=hidden-fixture"}, Volumes: map[string]struct{}{"/data": {}}}
			if mode == "unhealthy" {
				cfg.Healthcheck = &container.HealthConfig{Test: []string{"CMD", "false"}, Retries: 1, Interval: time.Second, Timeout: time.Second}
			}
			a, e := c.ContainerCreate(ctx, client.ContainerCreateOptions{Name: name, Config: cfg, NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{name: {NetworkID: net.ID}}}})
			if e != nil {
				t.Fatal(e)
			}
			defer c.ContainerRemove(ctx, a.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
			if mode != "stopped" {
				if e = d.StartContext(ctx, a.ID); e != nil {
					t.Fatal(e)
				}
			}
			// Verify the data itself on both successful replacement and recovery.
			var buf bytes.Buffer
			writer := tar.NewWriter(&buf)
			if err := writer.WriteHeader(&tar.Header{Name: "marker", Size: int64(len(id)), Mode: 0600}); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(writer, id); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := c.CopyToContainer(ctx, a.ID, client.CopyToContainerOptions{DestinationPath: "/data", Content: &buf}); err != nil {
				t.Fatal(err)
			}
			verifyData := func(instance string) {
				t.Helper()
				result, err := c.CopyFromContainer(ctx, instance, client.CopyFromContainerOptions{SourcePath: "/data/marker"})
				if err != nil {
					t.Fatal(err)
				}
				defer result.Content.Close()
				reader := tar.NewReader(result.Content)
				if _, err = reader.Next(); err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(io.LimitReader(reader, int64(len(id)+1)))
				if err != nil || string(data) != id {
					t.Fatal("volume marker changed", err)
				}
			}
			p, fp, e := d.Prepare(ctx, a.ID, "", "endpoint")
			if e != nil {
				t.Fatal(e)
			}
			v, _ := json.Marshal(p)
			if strings.Contains(string(v), "hidden-fixture") || !strings.HasPrefix(fp, "go1:") {
				t.Fatal("preview leaked raw inspect or lacks fingerprint")
			}
			receipt := Receipt{ID: id, Summary: p.Summary}
			stop := errors.New("worker interrupted")
			_, e = d.Replace(ctx, p, id, "endpoint", fp, func(step, candidate string, cutover bool) error {
				if mode == "interrupted" && step == "CANDIDATE" {
					return stop
				}
				receipt.CandidateID = candidate
				receipt.Cutover = cutover
				return nil
			})
			if mode == "interrupted" || mode == "unhealthy" {
				if e == nil {
					t.Fatal("replacement unexpectedly succeeded")
				}
				if _, e = Recover(ctx, d, receipt, func(string, string) error { return nil }); e != nil {
					t.Fatal(e)
				}
				got, e := d.InspectContext(ctx, a.ID)
				if e != nil || got.Name != "/"+name || !got.State.Running {
					t.Fatal("original not restored", e)
				}
				verifyData(a.ID)
				return
			}
			if receipt.CandidateID != "" {
				defer c.ContainerRemove(ctx, receipt.CandidateID, client.ContainerRemoveOptions{Force: true})
			}
			if e != nil {
				t.Fatal(e)
			}
			original, e := d.InspectContext(ctx, a.ID)
			if e != nil {
				t.Fatal(e)
			}
			active, e := d.InspectContext(ctx, name)
			if e != nil {
				t.Fatal(e)
			}
			if active.ID != receipt.CandidateID || active.Image != p.TargetImage || active.State.Running != p.WasRunning || original.Name != "/"+prior(id) || original.State.Running || active.Mounts[0].Name != original.Mounts[0].Name || active.NetworkSettings.Networks[name] == nil {
				t.Fatal("replacement lost retained identity, volume or network")
			}
			verifyData(active.ID)
		})
	}
}
