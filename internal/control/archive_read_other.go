//go:build !unix

package control

import "os"

const archiveReadFlags = os.O_RDONLY
