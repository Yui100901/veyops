package control

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

func TestImageReportPartialAndIdentity(t *testing.T) {
	for _, changed := range []bool{false, true} {
		calls := 0
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" {
				t.Errorf("unexpected write %s", r.Method)
			}
			w.Header().Set("Content-Type", "application/json")
			switch strings.TrimPrefix(r.URL.Path, "/v1.49") {
			case "/info":
				calls++
				id := "first"
				if calls == 2 && changed {
					id = "second"
				}
				fmt.Fprintf(w, `{"ID":%q}`, id)
			case "/containers/json":
				if r.URL.Query().Get("limit") != "501" {
					t.Error(r.URL)
				}
				http.Error(w, "sensitive remote error", 403)
			case "/networks":
				fmt.Fprint(w, "[]")
			case "/volumes":
				fmt.Fprint(w, `{"Volumes":[{"Name":"data","UsageData":{"Size":7}}]}`)
			default:
				t.Error(r.URL)
				http.NotFound(w, r)
			}
		}))
		c, e := client.New(client.WithHost("tcp://"+strings.TrimPrefix(s.URL, "http://")), client.WithAPIVersion("1.49"))
		if e != nil {
			t.Fatal(e)
		}
		report, e := readImageReport(t.Context(), c)
		c.Close()
		s.Close()
		if changed {
			if e == nil || report != nil {
				t.Fatal("report survived changed daemon")
			}
			continue
		}
		if e != nil || report.Complete || !slices.Equal(report.Errors, []string{"容器清单不可读"}) || len(report.Volumes) != 1 || report.Volumes[0]["bytes"] != int64(7) {
			t.Fatal(report, e)
		}
	}
}

func TestImageReportCache(t *testing.T) {
	var cache imageReportCache
	calls := 0
	read := func(context.Context) (*imageReport, error) { calls++; return &imageReport{At: now()}, nil }
	for _, key := range []string{"old", "old", "rotated"} {
		if _, e := cache.sample(t.Context(), key, read); e != nil {
			t.Fatal(e)
		}
	}
	if calls != 2 {
		t.Fatal("crossed endpoint identities or missed cache", calls)
	}
}

func TestLiveImageResourceReport(t *testing.T) {
	socket := os.Getenv("VEYOPS_TEST_ENGINE_SOCKET")
	if socket == "" {
		t.Skip("requires isolated Engine socket")
	}
	c, e := dockerendpoint.Open(socket, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	ctx := t.Context()
	name := "veyops-report-" + uuid.NewString()
	_, e = c.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name})
	if e != nil {
		t.Fatal(e)
	}
	defer c.VolumeRemove(ctx, name, client.VolumeRemoveOptions{})
	created, e := c.ContainerCreate(ctx, client.ContainerCreateOptions{Name: name, Config: &container.Config{Image: "busybox:1.36.1", Cmd: []string{"sleep", "120"}}, HostConfig: &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: name, Target: "/data", ReadOnly: true}}}})
	if e != nil {
		t.Fatal(e)
	}
	defer c.ContainerRemove(ctx, created.ID, client.ContainerRemoveOptions{Force: true})
	if _, e = c.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); e != nil {
		t.Fatal(e)
	}
	r, e := readImageReport(ctx, c)
	if e != nil {
		t.Fatal(e)
	}
	if !slices.ContainsFunc(r.Containers, func(v object) bool { return v["id"] == created.ID && v["name"] == name }) {
		t.Fatal("container missing", r.Errors)
	}
	for _, v := range r.Volumes {
		if v["name"] == name {
			users := v["consumers"].([]object)
			if len(users) != 1 || users[0]["name"] != name || users[0]["writable"] != false {
				t.Fatal(v)
			}
			return
		}
	}
	t.Fatal("volume missing", r.Errors)
}
