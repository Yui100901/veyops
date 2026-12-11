package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

// Exercise the same full-duplex stdin/stdout connection used by the Worker.
// The SFTP server leaves stdin open until the helper exits.
func TestReleaseCommandPipe(t *testing.T) {
	if len(os.Args) > 1 && os.Args[len(os.Args)-1] == "release-pipe-child" {
		id := "642b349e-f8bb-4ef4-84d6-136c98b7b3d1"
		err := run(context.Background(), []string{"activate-release", "/missing", strings.Join([]string{id, id, id}, ":"), id, ""})
		if err != nil && err.Error() == "缺少发布目录归属记录" {
			os.Exit(0)
		}
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestReleaseCommandPipe$", "--", "release-pipe-child")
	in, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = child.Start(); err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	server := sftp.NewRequestServer(struct {
		io.Reader
		io.WriteCloser
	}{out, in}, sftp.InMemHandler())
	defer server.Close()
	if err = server.Serve(); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	if err = child.Wait(); err != nil {
		t.Fatal(err)
	}
}
