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

func TestReleaseLocks(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux ownership checks")
	}
	if _, err := exec.LookPath("realpath"); err != nil {
		t.Skip("requires Linux coreutils")
	}
	root, err := os.MkdirTemp("/tmp", "veyops-lock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	namespace := filepath.Join(root, "locks")
	req := LockRequest{ProjectID: uuid.NewString(), ServiceID: uuid.NewString(), EnvironmentID: uuid.NewString(), RunID: uuid.NewString(), Root: filepath.Join(root, "release"), Graph: true}
	first, err := PlanLock(req)
	if err != nil {
		t.Fatal(err)
	}
	req.ServiceID = uuid.NewString()
	second, err := PlanLock(req)
	if err != nil {
		t.Fatal(err)
	}
	run := func(command string, want int) {
		t.Helper()
		// Use a test-owned parent. The namespace and child ownership checks
		// still run with real Linux permissions, mkdir and rmdir.
		command = strings.ReplaceAll(command, parentGuard, "true")
		command = strings.ReplaceAll(command, lockDirectory, namespace)
		cmd := exec.Command("sh", "-c", command)
		output, _ := cmd.CombinedOutput()
		if got := cmd.ProcessState.ExitCode(); got != want {
			t.Fatalf("exit %d, want %d: %s", got, want, output)
		}
	}
	run(first.Acquire, 0)
	run(second.Acquire, 75)
	run(second.Release, 75)
	run(first.Release, 0)
	run(second.Acquire, 0)
	run(second.Release, 0)
	if err := os.Symlink(root, req.Root); err != nil {
		t.Fatal(err)
	}
	run(first.Acquire, 76)
	if err := os.Remove(req.Root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".veyops-managed"), []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	run(first.Acquire, 76)
	req.Root = "/opt/demo/../other"
	if _, err = PlanLock(req); err == nil {
		t.Fatal("accepted noncanonical deployment path")
	}
}
