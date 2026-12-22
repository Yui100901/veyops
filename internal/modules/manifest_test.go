package modules

import (
	"slices"
	"strings"
	"testing"
)

func TestPlan(t *testing.T) {
	full, err := Resolve("")
	if err != nil || len(full.Names()) != len(Definitions()) || len(full.Degraded()) != 0 {
		t.Fatal(err)
	}
	p, err := Resolve("core,access,resources,nodes,credentials,servers,monitor")
	if err != nil || p.Has("projects") || p.Allows("task", "GRAPH_MODULE") || !p.Allows("timer", "SampleServices") || !slices.Contains(p.Degraded()["monitor"], "projects") {
		t.Fatal(p, err)
	}
	names := p.Names()
	names[0] = "changed"
	if p.Has("changed") || slices.Contains(p.Names(), "changed") {
		t.Fatal("plan was mutated")
	}
	for _, s := range []string{"core,access,flows", "core,access,unknown", "core,access,access", "core,access,"} {
		if _, err := Resolve(s); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
}
func TestRejectBrokenDependencies(t *testing.T) {
	for _, tt := range []struct{ id, path string }{{"no-such-module", "core -> no-such-module"}, {"access", "core -> access -> core"}} {
		ds := Definitions()
		ds[0].Requires = []string{tt.id}
		if err := Validate(ds, nil); err == nil || !strings.Contains(err.Error(), tt.path) {
			t.Fatal(err)
		}
	}
	ds := Definitions()
	for _, bad := range []Entry{{"task", "missing", "NEW_TASK"}, {"task", "core", "NODE_ACTION"}} {
		if err := Validate(ds, append(Entries(), bad)); err == nil || !strings.Contains(err.Error(), bad.Name) {
			t.Fatal(err)
		}
	}
}
