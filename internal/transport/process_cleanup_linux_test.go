package transport

import (
	"bufio"
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCancelledWorkspaceProcessReleasesGroupAndHandles(t *testing.T) {
	dir := t.TempDir()
	countFiles := func() int {
		t.Helper()
		files, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(files)
	}
	// Go's poller initializes persistent descriptors on first use of a pipe.
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	writer.Close()
	initial := countFiles()
	for range 3 {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		cmd := Command(ctx, "sh", "-c", "sleep 30 & echo $!; wait")
		release, err := InWorkspace(cmd, dir, ".")
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			release()
			cancel()
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			release()
			cancel()
			t.Fatal(err)
		}
		line, readErr := bufio.NewReader(stdout).ReadString('\n')
		cancel()
		cancel()
		waitErr := cmd.Wait()
		release()
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		if readErr != nil || err != nil || pid <= 0 || waitErr == nil {
			t.Fatal("fixture did not start or cancel", line, readErr, err, waitErr)
		}
		until := time.Now().Add(3 * time.Second)
		for {
			if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				break
			}
			if time.Now().After(until) {
				t.Fatalf("descendant %d survived process-group cancellation", pid)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if got := countFiles(); got > initial {
		t.Fatalf("open file descriptors increased from %d to %d", initial, got)
	}
}
