// Package mountscan shares the bounded, read-only Linux probe with the compatibility API.
package mountscan

import (
	_ "embed"
	"strings"
)

//go:embed scan.py
var scanTemplate string

//go:embed identity.py
var identity string

// WithIdentity builds a self-contained remote script for both sampling and scanning.
func WithIdentity(template string) string {
	return strings.Replace(template, "# VEYOPS_MOUNT_IDENTITY", identity, 1)
}

var Probe = WithIdentity(scanTemplate)
