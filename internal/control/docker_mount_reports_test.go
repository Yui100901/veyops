package control

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/Yui100901/docker-manager/sdk/engine"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

func TestLiveMountInventory(t *testing.T) {
	if os.Getenv("TEST_DOCKER_CLASSIC_PAIR") == "" {
		t.Skip("requires isolated test Engine")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	socket := os.Getenv("TEST_DOCKER_SOURCE_SOCKET")
	if socket == "" {
		t.Fatal("missing source socket")
	}
	c, err := engine.New(engine.Options{Host: "unix://" + socket})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	name := "veyops-mount-" + uuid.NewString()
	_, err = c.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := c.VolumeRemove(ctx, name, client.VolumeRemoveOptions{}); err != nil {
			t.Error(err)
		}
	}()
	var removed string
	for _, dest := range []string{"/first", "/replacement"} {
		item, err := c.ContainerCreate(ctx, client.ContainerCreateOptions{Name: name, Config: &container.Config{Image: os.Getenv("TEST_DOCKER_IMAGE")}, HostConfig: &container.HostConfig{Binds: []string{name + ":" + dest + ":ro"}}})
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() {
				if _, err := c.ContainerRemove(ctx, item.ID, client.ContainerRemoveOptions{}); err != nil {
					t.Error(err)
				}
			}()
			inventory, err := readMountInventory(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, v := range inventory.Containers {
				if removed != "" && v["id"] == removed {
					t.Fatalf("obsolete instance present: %v", v)
				}
				if v["name"] != name {
					continue
				}
				if v["id"] != item.ID {
					t.Fatal(v)
				}
				for _, m := range v["mounts"].([]object) {
					if m["name"] == name && m["target"] == dest && m["rw"] == false {
						found = true
					}
				}
			}
			if !found {
				t.Fatalf("missing current read-only mount for %s: %v", item.ID, inventory.Notes)
			}
		}()
		removed = item.ID
	}
}
