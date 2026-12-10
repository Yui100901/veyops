package transport

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Command accepts a trusted host executable and argv. Repository commands are
// dispatched through the platform's isolated build runner.
func Command(ctx context.Context, binary string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.WaitDelay = 2 * time.Second
	processGroup(cmd)
	return cmd
}

// InWorkspace resolves a selected subdirectory before launching a trusted tool.
// Hold the directory handle until Wait returns so a local rename cannot redirect it.
func InWorkspace(cmd *exec.Cmd, root, relative string) (func(), error) {
	if !fs.ValidPath(relative) || strings.ContainsAny(relative, "\\:\x00") {
		return nil, errors.New("invalid workspace directory")
	}
	base, e := os.OpenRoot(root)
	if e != nil {
		return nil, e
	}
	defer base.Close()
	d, e := base.Open(relative)
	if e != nil {
		return nil, e
	}
	info, e := d.Stat()
	if e != nil || !info.IsDir() {
		d.Close()
		return nil, errors.New("expected workspace directory")
	}
	cmd.Dir = workingDirectory(d, filepath.Join(root, filepath.FromSlash(relative)))
	return func() { d.Close() }, nil
}
