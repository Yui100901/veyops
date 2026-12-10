//go:build !unix && !windows

package tasklog

import "os"

// File removal is supported on Unix worker hosts, where link counts can be verified.
func singleLink(*os.Root, string, os.FileInfo) bool { return false }
