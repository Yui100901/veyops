package control

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

func TestTransferCleanupRejectsReplacedVolume(t *testing.T) {
	owner := uuid.NewString()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.48")
		w.Header().Set("Content-Type", "application/json")
		if r.Method != "HEAD" && r.Method != "GET" {
			t.Errorf("unexpected mutation %s", r.URL)
			w.WriteHeader(409)
			return
		}
		switch strings.TrimPrefix(r.URL.Path, "/v1.48") {
		case "/_ping":
			fmt.Fprint(w, "OK")
		case "/info":
			fmt.Fprint(w, `{"ID":"fixture"}`)
		case "/containers/json", "/networks":
			fmt.Fprint(w, "[]")
		case "/volumes":
			fmt.Fprintf(w, `{"Volumes":[{"Name":"data","CreatedAt":"old","Labels":{"io.veyops.app-transfer":%q}}]}`, owner)
		case "/volumes/data":
			fmt.Fprintf(w, `{"Name":"data","CreatedAt":"new","Labels":{"io.veyops.app-transfer":%q}}`, owner)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	c, err := dockerendpoint.Open("/var/run/docker.sock", func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", s.Listener.Addr().String())
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var receipts []string
	err = cleanupTransferResources(t.Context(), c, owner, "fixture", func() error { return nil }, func(kind, name, status string) error {
		receipts = append(receipts, kind+"/"+name+"/"+status)
		return nil
	})
	if err == nil || len(receipts) == 0 || receipts[len(receipts)-1] != "volume/data/UNKNOWN" {
		t.Fatal(err, receipts)
	}
}

func TestLiveTransferCleanup(t *testing.T) {
	if os.Getenv("TEST_DOCKER_CLASSIC_PAIR") == "" {
		t.Skip("requires the isolated transfer Engine")
	}
	ctx := t.Context()
	c, err := dockerendpoint.Open(os.Getenv("TEST_DOCKER_SOURCE_SOCKET"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	info, err := c.Info(ctx, client.InfoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	owner := uuid.NewString()
	labels := map[string]string{transferOwnerLabel: owner}
	name := "veyops-cleanup-" + owner
	_, err = c.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name, Labels: labels})
	if err != nil {
		t.Fatal(err)
	}
	defer c.VolumeRemove(ctx, name, client.VolumeRemoveOptions{})
	_, err = c.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name + "-foreign", Labels: map[string]string{transferOwnerLabel: uuid.NewString()}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.VolumeRemove(ctx, name+"-foreign", client.VolumeRemoveOptions{})
	network, err := c.NetworkCreate(ctx, name, client.NetworkCreateOptions{Labels: labels})
	if err != nil {
		t.Fatal(err)
	}
	defer c.NetworkRemove(ctx, network.ID, client.NetworkRemoveOptions{})
	helper, err := c.ContainerCreate(ctx, client.ContainerCreateOptions{Config: &container.Config{Image: os.Getenv("TEST_DOCKER_IMAGE"), Cmd: []string{"sleep", "120"}, Labels: map[string]string{transferOwnerLabel: "helper-" + owner}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.ContainerRemove(ctx, helper.ID, client.ContainerRemoveOptions{Force: true})
	if _, err = c.ContainerStart(ctx, helper.ID, client.ContainerStartOptions{}); err != nil {
		t.Fatal(err)
	}
	rows := map[string]string{}
	journal := func(kind, name, status string) error { rows[kind+"/"+name] = status; return nil }
	guard := func() error { return nil }
	if err = cleanupTransferResources(ctx, c, owner, "wrong-"+info.Info.ID, guard, journal); err == nil || len(rows) != 0 {
		t.Fatal(err, rows)
	}
	broken := errors.New("journal unavailable")
	if err = cleanupTransferResources(ctx, c, owner, info.Info.ID, guard, func(string, string, string) error { return broken }); !errors.Is(err, broken) {
		t.Fatal(err)
	}
	live, err := c.ContainerInspect(ctx, helper.ID, client.ContainerInspectOptions{})
	if err != nil || live.Container.State == nil || !live.Container.State.Running {
		t.Fatal("journal failure affected running container", err)
	}
	if err = cleanupTransferResources(ctx, c, owner, info.Info.ID, guard, journal); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"container/" + helper.ID, "volume/" + name, "network/" + name} {
		if rows[k] != "CLEANED" {
			t.Fatal(rows)
		}
	}
	if len(rows) != 3 {
		t.Fatal(rows)
	}
	if _, err = c.VolumeInspect(ctx, name+"-foreign", client.VolumeInspectOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err = c.VolumeInspect(ctx, name, client.VolumeInspectOptions{}); !errdefs.IsNotFound(err) {
		t.Fatal("volume still exists", err)
	}
	clear(rows)
	if err = cleanupTransferResources(ctx, c, owner, info.Info.ID, guard, journal); err != nil || len(rows) != 0 {
		t.Fatal(err, rows)
	}
}
