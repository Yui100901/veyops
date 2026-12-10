package dockerrecreation

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Yui100901/docker-manager/sdk/engine"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

func TestLiveRecoverAfterRename(t *testing.T) {
	socket := os.Getenv("VEYOPS_TEST_RECOVERY_SOCKET")
	if socket == "" {
		t.Skip("requires isolated Docker socket")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	c, e := engine.New(engine.Options{Host: "unix://" + socket})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	d := New(c)
	engineID, e := d.DaemonID(ctx)
	if e != nil {
		t.Fatal(e)
	}
	image := os.Getenv("TEST_DOCKER_IMAGE")
	if image == "" {
		image = "busybox:1.36.1"
	}
	for _, running := range []bool{false, true} {
		func() {
			id := uuid.NewString()
			name := "veyops-recovery-test-" + id
			create := func(name string, labels map[string]string) string {
				v, e := c.ContainerCreate(ctx, client.ContainerCreateOptions{Name: name, Config: &container.Config{Image: image, Cmd: []string{"sleep", "120"}, Labels: labels}})
				if e != nil {
					t.Fatal(e)
				}
				return v.ID
			}
			old := create(prior(id), nil)
			defer c.ContainerRemove(context.WithoutCancel(ctx), old, client.ContainerRemoveOptions{Force: true})
			candidate := create(name, map[string]string{"io.veyops.recreation": id})
			defer c.ContainerRemove(context.WithoutCancel(ctx), candidate, client.ContainerRemoveOptions{Force: true})
			if running {
				if e = d.StartContext(ctx, candidate); e != nil {
					t.Fatal(e)
				}
			}
			inspect, e := d.InspectContext(ctx, old)
			if e != nil {
				t.Fatal(e)
			}
			r := Receipt{ID: id, Cutover: true, Summary: Summary{EngineID: engineID, OriginalID: old, OriginalImage: inspect.Image, TargetImage: inspect.Image, Name: name, WasRunning: running, RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled}}}
			interrupted := errors.New("worker stopped")
			_, e = Recover(ctx, d, r, func(step, found string) error {
				if found != candidate {
					t.Fatal("bad candidate ID", found)
				}
				r.CandidateID = found
				if step == "RESTORE_NAME" {
					return interrupted
				}
				return nil
			})
			if !errors.Is(e, interrupted) {
				t.Fatal("expected interrupted rename", e)
			}
			if _, e = Recover(ctx, d, r, func(string, string) error { return nil }); e != nil {
				t.Fatal(e)
			}
			restored, e := d.InspectContext(ctx, old)
			if e != nil || restored.Name != "/"+name || restored.State.Running != running {
				t.Fatal("wrong restored state", e)
			}
		}()
	}
}
