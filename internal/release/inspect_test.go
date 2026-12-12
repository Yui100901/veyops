package release

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestLinkProbe(t *testing.T) {
	id := uuid.NewString()
	req := LockRequest{ProjectID: uuid.NewString(), ServiceID: uuid.NewString(), EnvironmentID: uuid.NewString(), RunID: uuid.NewString(), Root: "/srv/app", Graph: true}
	cmd, err := LinkProbe(req)
	if err != nil || strings.Contains(cmd, "%!") || strings.Contains(cmd, "rm --") || strings.Contains(cmd, "mkdir ") {
		t.Fatal(err, cmd)
	}
	for _, bad := range []string{"NONE\nCLEAR\n/srv/other\n", "NONE\n?\n/srv/app\n", id + "\nCLEAR\n/srv/app\nextra\n", "../wrong\nCLEAR\n/srv/app\n"} {
		if _, err := ParseLinkState(req.Root, bad); err == nil {
			t.Fatal(bad)
		}
	}
	if state, err := ParseLinkState("~/site", id+"\nHELD\n/home/demo/site\n"); err != nil || state.Version != id || !state.Held {
		t.Fatal(state, err)
	}
	if runtime.GOOS != "linux" {
		return
	}
	dir := t.TempDir()
	req.Root = filepath.Join(dir, "site")
	command, err := LinkProbe(req)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := PlanLock(req)
	if err != nil {
		t.Fatal(err)
	}
	locks := filepath.Join(dir, "locks")
	// Bind the parent guard to the private fixture too. Some build hosts
	// symlink /var/tmp. The production guard must still reject that layout.
	guard := strings.ReplaceAll(parentGuard, "/var/tmp", shellPath(dir))
	guard = strings.ReplaceAll(guard, "0:1777", "$(id -u):700")
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	command = strings.ReplaceAll(command, parentGuard, guard)
	command = strings.ReplaceAll(command, lockDirectory, locks)
	read := func(want string, held bool) {
		t.Helper()
		data, err := exec.CommandContext(t.Context(), "bash", "-c", command).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v", data, err)
		}
		got, err := ParseLinkState(req.Root, string(data))
		if err != nil || got.Version != want || got.Held != held {
			t.Fatalf("%+v %v", got, err)
		}
	}
	read("NONE", false)
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := exec.CommandContext(t.Context(), "bash", "-c", command).Run(); err == nil {
		t.Fatal("unsafe lock parent accepted")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(req.Root, "releases", id), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(req.Root, ".veyops-managed"), []byte(strings.Join([]string{req.ProjectID, req.ServiceID, req.EnvironmentID}, ":")), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("releases/"+id, filepath.Join(req.Root, "current")); err != nil {
		t.Fatal(err)
	}
	read(id, false)
	if err := os.MkdirAll(filepath.Join(locks, filepath.Base(plan.Paths[0])), 0700); err != nil {
		t.Fatal(err)
	}
	read(id, true)
	if err := os.WriteFile(filepath.Join(req.Root, ".veyops-managed"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := exec.CommandContext(t.Context(), "bash", "-c", command).Run(); err == nil {
		t.Fatal("changed owner accepted")
	}
}
