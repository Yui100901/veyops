//go:build linux

package mountscan

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegisteredDirectoriesOnLinux(t *testing.T) {
	// Resolve the actual mount containing TempDir; CI containers often use overlayfs.
	root := t.TempDir()
	raw, e := os.ReadFile("/proc/self/mountinfo")
	if e != nil {
		t.Fatal(e)
	}
	var mount, id, device string
	for line := range strings.SplitSeq(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) > 5 && (root == f[4] || strings.HasPrefix(root, strings.TrimRight(f[4], "/")+"/")) && len(f[4]) >= len(mount) {
			mount, id, device = f[4], f[0], f[2]
		}
	}
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	if e = os.WriteFile(first, []byte(strings.Repeat("x", 8192)), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.Link(first, second); e != nil {
		t.Fatal(e)
	}
	run := func(dev string, paths ...string) map[string]any {
		args, _ := json.Marshal(map[string]any{"mount": mount, "id": id, "device": dev, "paths": paths, "registeredImages": false})
		c := exec.Command("python3", "-I", "-S", "-c", Probe, string(args))
		c.Stdin = strings.NewReader("null")
		out, e := c.CombinedOutput()
		if e != nil {
			t.Fatal(e, string(out))
		}
		var result map[string]any
		if e = json.Unmarshal(out, &result); e != nil {
			t.Fatal(e)
		}
		return result
	}
	rows := run(device, root, first, second)["rows"].([]any)
	if len(rows) != 3 {
		t.Fatal(rows)
	}
	var counted int
	for _, item := range rows {
		r := item.(map[string]any)
		if r["ok"] != true {
			t.Fatal(r)
		}
		if r["key"] != 0.0 && r["bytes"].(float64) > 0 {
			counted++
		}
	}
	if counted != 1 || run("changed", root)["changed"] != true {
		t.Fatal("shared inode or mount identity", rows)
	}
	t.Run("search-only ancestor", func(t *testing.T) {
		parent := filepath.Join(root, "parent")
		site := filepath.Join(parent, "site")
		if err := os.MkdirAll(site, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(site, "data"), []byte(strings.Repeat("x", 8192)), 0600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(root, "link")
		if err := os.Symlink(parent, link); err != nil {
			t.Fatal(err)
		}
		entry := func(path string) map[string]any {
			t.Helper()
			return run(device, path)["rows"].([]any)[0].(map[string]any)
		}
		t.Cleanup(func() { os.Chmod(parent, 0700) })
		if err := os.Chmod(parent, 0100); err != nil {
			t.Fatal(err)
		}
		if row := entry(site); row["ok"] != true || row["bytes"].(float64) < 8192 {
			t.Fatal("readable child not counted", row)
		}
		if row := entry(filepath.Join(link, "site")); row["ok"] != false {
			t.Fatal("followed a symlink in an ancestor", row)
		}
		if os.Geteuid() == 0 {
			return // root can bypass directory permissions
		}
		if row := entry(parent); row["ok"] != false {
			t.Fatal("enumerated a search-only directory", row)
		}
		if err := os.Chmod(parent, 0); err != nil {
			t.Fatal(err)
		}
		if row := entry(site); row["ok"] != false {
			t.Fatal("entered a directory without search permission", row)
		}
	})
}
