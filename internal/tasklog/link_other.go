//go:build !unix

package tasklog

import "os"

// File removal is supported on Unix worker hosts, where link counts can be verified.
func singleLink(os.FileInfo) bool { return false }
