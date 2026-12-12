//go:build linux

package transport

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func processGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		e := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(e, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return e
	}
}
func workingDirectory(d *os.File, _ string) string { return fmt.Sprintf("/proc/self/fd/%d", d.Fd()) }
