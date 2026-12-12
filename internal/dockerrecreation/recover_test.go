package dockerrecreation

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
)

type fixture struct {
	items  map[string]*container.InspectResponse
	events []string
	engine string
}

func (f *fixture) OwnedIDs(_ context.Context, op string) ([]string, error) {
	var ids []string
	for id, c := range f.items {
		if c.Config.Labels["io.veyops.recreation"] == op {
			ids = append(ids, id)
		}
	}
	return ids, nil
}
func (f *fixture) DaemonID(context.Context) (string, error) { return f.engine, nil }
func (f *fixture) InspectContext(_ context.Context, ref string) (container.InspectResponse, error) {
	for _, c := range f.items {
		if c.ID == ref || c.Name == "/"+ref {
			return *c, nil
		}
	}
	return container.InspectResponse{}, errdefs.ErrNotFound
}
func (f *fixture) StopContext(_ context.Context, id string) error {
	f.events = append(f.events, "stop:"+id)
	f.items[id].State = &container.State{Status: container.StateExited}
	return nil
}
func (f *fixture) StartContext(_ context.Context, id string) error {
	f.events = append(f.events, "start:"+id)
	f.items[id].State = &container.State{Status: container.StateRunning, Running: true}
	return nil
}
func (f *fixture) RemoveContext(_ context.Context, id string, force, volumes bool) error {
	if force || volumes || id == "old" {
		return errors.New("unexpected removal")
	}
	f.events = append(f.events, "remove:"+id)
	delete(f.items, id)
	return nil
}
func (f *fixture) RenameContext(_ context.Context, id, name string) error {
	f.events = append(f.events, "rename:"+id)
	f.items[id].Name = "/" + name
	return nil
}
func (f *fixture) SetRestartPolicy(_ context.Context, id string, p container.RestartPolicy) error {
	f.events = append(f.events, "policy:"+id)
	f.items[id].HostConfig.RestartPolicy = p
	return nil
}
func sample(running bool) (*fixture, Receipt) {
	s := Summary{"engine", "old", "source", "target", "app", running, container.RestartPolicy{Name: container.RestartPolicyAlways}}
	r := Receipt{ID: "op", Summary: s, Cutover: true}
	old := &container.InspectResponse{ID: "old", Image: "source", Name: "/veyops-previous-op", State: &container.State{Status: container.StateExited}, HostConfig: &container.HostConfig{}, Config: &container.Config{}}
	c := &container.InspectResponse{ID: "new", Image: "target", Name: "/app", State: &container.State{Status: container.StateRunning, Running: true}, HostConfig: &container.HostConfig{}, Config: &container.Config{Labels: map[string]string{"io.veyops.recreation": "op"}}}
	return &fixture{map[string]*container.InspectResponse{"old": old, "new": c}, nil, "engine"}, r
}
func TestRecoveryCanResumeAtEveryMutation(t *testing.T) {
	for _, running := range []bool{false, true} {
		for stop := 0; stop < 5; stop++ {
			f, r := sample(running)
			i := 0
			before := func(s, id string) error {
				if id != "new" {
					t.Fatalf("discovered candidate %q", id)
				}
				r.CandidateID = id
				if i == stop {
					return errors.New("simulated worker exit")
				}
				i++
				return nil
			}
			Recover(t.Context(), f, r, before)
			result, e := Recover(t.Context(), f, r, func(string, string) error { return nil })
			if e != nil || !strings.HasPrefix(result, "RESTORED_") || f.items["old"].Name != "/app" || f.items["old"].State.Running != running || len(f.items) != 1 {
				t.Fatalf("stop %d result %s: %v", stop, result, e)
			}
			n := len(f.events)
			_, e = Recover(t.Context(), f, r, func(string, string) error { return nil })
			if e != nil || len(f.events) != n {
				t.Fatal("recovery replay repeated a mutation", e)
			}
		}
	}
}
func TestRecoveryRequiresMatchingIdentity(t *testing.T) {
	for _, change := range []func(*fixture, *Receipt){func(f *fixture, _ *Receipt) { f.engine = "other" }, func(f *fixture, _ *Receipt) { f.items["new"].Config.Labels = nil }, func(f *fixture, _ *Receipt) { f.items["old"].Image = "changed" }, func(f *fixture, r *Receipt) { r.CandidateID = "new"; f.items["new"].Name = "/manually-renamed" }, func(f *fixture, r *Receipt) { r.CandidateID = "another" }} {
		f, r := sample(true)
		change(f, &r)
		_, e := Recover(t.Context(), f, r, func(string, string) error { return nil })
		if e == nil || len(f.events) != 0 {
			t.Fatal("changed identity triggered a mutation", f.events)
		}
	}
}

func TestLostCandidateIDAndExternalRename(t *testing.T) {
	f, r := sample(true)
	f.items["new"].Name = "/changed-after-create"
	if _, e := Recover(t.Context(), f, r, func(string, string) error { return nil }); e == nil || len(f.events) != 0 {
		t.Fatal("renamed candidate accepted after lost create acknowledgement", e)
	}
}
