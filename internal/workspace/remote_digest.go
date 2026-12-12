package workspace

import (
	_ "embed"
	"strings"
)

//go:embed remote_digest.sh
var remoteDigest string

// RemoteDigest is the same v1 manifest protocol for snapshot creation,
// materialization, independent verification and managed cleanup.
func RemoteDigest() string {
	return strings.ReplaceAll(remoteDigest, "\r\n", "\n")
}
