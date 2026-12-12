//go:build !unix

package archivefile

import "os"

const archiveReadFlags = os.O_RDONLY
