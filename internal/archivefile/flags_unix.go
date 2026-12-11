//go:build unix

package archivefile

import "syscall"

// A file replaced by a FIFO between Lstat and open must not block the request.
const archiveReadFlags = syscall.O_RDONLY | syscall.O_NONBLOCK
