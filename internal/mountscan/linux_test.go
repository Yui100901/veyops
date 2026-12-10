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
	run := func(dev string) map[string]any {
		args, _ := json.Marshal(map[string]any{"mount": mount, "id": id, "device": dev, "paths": []string{root, first, second}, "registeredImages": false})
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
	rows := run(device)["rows"].([]any)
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
	if counted != 1 || run("changed")["changed"] != true {
		t.Fatal("shared inode or mount identity", rows)
	}
}
