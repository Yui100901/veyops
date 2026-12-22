// Package depcache stores integrity-pinned dependency downloads separately
// from workspaces, artifact references and credential bindings.
package depcache

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/runledger"
)

type Config struct {
	Tool      string `json:"tool"`
	Lock      string `json:"lockFile"`
	Toolchain string `json:"toolchain"`
	MaxMiB    int    `json:"maxMiB"`
	Days      int    `json:"expireDays"`
}

var version = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,79}$")
var segment = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.+-]{0,159}$")
var digest = regexp.MustCompile("^[0-9a-f]{64}$")

func relative(name string) bool {
	if len(name) > 300 || path.Clean(name) != name {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) > 20 {
		return false
	}
	for _, p := range parts {
		if !segment.MatchString(p) {
			return false
		}
	}
	return true
}

func (c Config) Valid() bool {
	if c.MaxMiB < 1 || c.MaxMiB > 256 || c.Days < 1 || c.Days > 90 || !version.MatchString(c.Toolchain) || !relative(c.Lock) {
		return false
	}
	switch c.Tool {
	case "NPM":
		return path.Base(c.Lock) == "package-lock.json"
	case "MAVEN":
		return strings.HasSuffix(c.Lock, ".sha256")
	case "NUGET":
		return path.Base(c.Lock) == "packages.lock.json"
	}
	return false
}
func Decode(v any) (Config, bool) {
	var c Config
	data, err := json.Marshal(v)
	if err != nil || json.Unmarshal(data, &c) != nil {
		return c, false
	}
	return c, c.Valid()
}

func Bucket(project, server, flow, node string) string {
	return runledger.Hash([]string{"deps-v1", project, server, flow, node})
}

type Binding struct {
	Config
	Bucket string `json:"bucket"`
	Trust  string `json:"trust"`
	Mode   string `json:"mode"`
}

func (b Binding) Valid() bool {
	return b.Config.Valid() && digest.MatchString(b.Bucket) && digest.MatchString(b.Trust) && (b.Mode == "USE" || b.Mode == "SKIP" || b.Mode == "REBUILD")
}
func (b Binding) Key(lockPlatform string) string {
	return runledger.Hash([]string{b.Bucket, b.Trust, b.Tool, b.Toolchain, lockPlatform})
}

type Receipt struct {
	Tool     string `json:"tool"`
	Status   string `json:"status"`
	Restored int64  `json:"restoredBytes"`
	Saved    int64  `json:"savedBytes"`
	Capacity int    `json:"maxMiB"`
}

func (r Receipt) Valid() bool {
	if r.Tool != "NPM" && r.Tool != "MAVEN" && r.Tool != "NUGET" || r.Capacity < 1 || r.Capacity > 256 || r.Restored < 0 || r.Saved < 0 || max(r.Restored, r.Saved) > int64(r.Capacity)<<20 {
		return false
	}
	switch r.Status {
	case "HIT", "MISS", "REBUILD", "SKIP", "UNAVAILABLE", "UNPINNED", "CORRUPT", "BYPASS_SECRETS":
		return true
	}
	return false
}
