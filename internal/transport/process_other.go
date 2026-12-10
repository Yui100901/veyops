//go:build !linux

package transport

import (
	"os"
	"os/exec"
)

func processGroup(*exec.Cmd)                          {}
func workingDirectory(_ *os.File, path string) string { return path }
