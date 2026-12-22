package modules

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestInstallation(t *testing.T) {
	for _, v := range Presets() {
		s, err := NewInstallation(v.ID)
		if err != nil {
			t.Fatal(err)
		}
		p, err := s.Resolve()
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(p.InstalledNames(), p.Names()) || !p.Has("core") || !p.Has("access") {
			t.Fatal(v)
		}
		if _, err := Resolve(strings.Join(p.Names(), ",")); err != nil {
			t.Fatal(err)
		}
	}
	custom, err := Choices("", "delivery,nodes,projects", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	p, err := custom.Resolve()
	if err != nil || !p.Has("flows") || !p.Has("servers") || !p.Has("credentials") {
		t.Fatal(err, p)
	}
	full, _ := Choices("full", "", "", "", "monitor")
	selected, err := full.Resolve()
	if err != nil || selected.Has("delivery") || !selected.Installed("delivery") || selected.Has("logs") || !selected.Has("servers") {
		t.Fatal(err, selected)
	}
	edited, err := Choices("monitor", "", "https", "notifications", "")
	if err != nil {
		t.Fatal(err)
	}
	more, err := edited.Resolve()
	if err != nil || more.Has("notifications") || !more.Has("https") {
		t.Fatal(err)
	}
	if v := Changes(selected, more); !slices.Contains(v.Remove, "delivery") || !slices.Contains(v.Enable, "https") {
		t.Fatal(v)
	}
	for _, args := range [][5]string{
		{"iot", "", "", "credentials", ""}, {"monitor", "", "", "", "flows"}, {"full", "", "", "core", ""},
		{"monitor", "", "monitor", "", ""}, {"wrong", "", "", "", ""}, {"", "unknown", "", "", ""}, {"monitor", "delivery", "", "", ""},
	} {
		if _, err := Choices(args[0], args[1], args[2], args[3], args[4]); err == nil {
			t.Fatal("accepted", args)
		}
	}
	bad := Definitions()
	bad[0].Requires = []string{"access"}
	if _, err := full.resolve(bad); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatal(err)
	}
}

func TestInstallationFile(t *testing.T) {
	for _, k := range []string{"VEYOPS_MODULE_FILE", "VEYOPS_MODULES", "VEYOPS_PRESET"} {
		t.Setenv(k, "")
	}
	t.Setenv("DATA_DIR", t.TempDir())
	if p, e := LoadPlan(); e != nil || len(p.Names()) != len(Definitions()) {
		t.Fatal(p, e)
	}
	t.Setenv("VEYOPS_PRESET", "monitor")
	if p, e := LoadPlan(); e != nil || p.Has("flows") || !p.Has("monitor") {
		t.Fatal(p, e)
	}
	t.Setenv("VEYOPS_PRESET", "")
	t.Setenv("VEYOPS_MODULE_FILE", filepath.Join(os.Getenv("DATA_DIR"), "install", "modules.json"))
	if _, e := LoadPlan(); e == nil {
		t.Fatal("missing explicit manifest silently widened selection")
	}
	spec, _ := NewInstallation("monitor")
	var writes atomic.Int64
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			_, created, e := Install(Path(), spec)
			if e != nil {
				t.Error(e)
			}
			if created {
				writes.Add(1)
			}
		})
	}
	wg.Wait()
	if writes.Load() != 1 {
		t.Fatal(writes.Load())
	}
	b, e := os.ReadFile(Path())
	if e != nil {
		t.Fatal(e)
	}
	if p, e := LoadPlan(); e != nil || p.Has("projects") {
		t.Fatal(e)
	}
	t.Setenv("VEYOPS_MODULES", "*")
	if _, e := LoadPlan(); e == nil {
		t.Fatal("widened selection")
	}
	t.Setenv("VEYOPS_MODULES", "")
	for _, input := range []string{
		"", "{}", string(b) + "{}", strings.Replace(string(b), "version", "VERSION", 1), strings.Replace(string(b), "{", `{"version":1,`, 1),
		strings.Replace(string(b), "exclude", "ignore", 1), string(b) + strings.Repeat(" ", configLimit),
		strings.Replace(string(b), "1", "3", 1), strings.Replace(string(b), "monitor", "unknown", 1),
	} {
		if e = os.WriteFile(Path(), []byte(input), 0600); e != nil {
			t.Fatal(e)
		}
		if _, e = LoadPlan(); e == nil {
			t.Fatal("accepted corrupted file")
		}
		if _, _, e = Install(Path(), spec); e == nil {
			t.Fatal("silently repaired corrupted file")
		}
		after, e := os.ReadFile(Path())
		if e != nil || !bytes.Equal(after, []byte(input)) {
			t.Fatal("installation overwrote user edits")
		}
	}
	spec.Enable = []string{}
	b, _ = json.Marshal(spec)
	if e = os.WriteFile(Path(), b, 0600); e != nil {
		t.Fatal(e)
	}
	current, p, e := Load()
	if e != nil || !slices.Equal(p.Names(), []string{"access", "core"}) || !p.Installed("monitor") || len(current.Enable) != 0 {
		t.Fatal(current, p, e)
	}
}
