// Package mountscan shares the bounded, read-only Linux probe with the compatibility API.
package mountscan

import _ "embed"

//go:embed scan.py
var Probe string
