package control

import (
	"regexp"
	"strings"
)

const tagRefRoot = "refs/tags/"

// Keep the grammar small: one literal prefix with a trailing star, or
// SemVer 2.0 with an optional lower-case v. Never evaluate a user regexp.
const semverNumber = `(0|[1-9][0-9]*)`
const semverPre = `(` + semverNumber + `|[0-9]*[A-Za-z-][0-9A-Za-z-]*)`

var releaseTag = regexp.MustCompile(`^v?` + semverNumber + `\.` + semverNumber + `\.` + semverNumber +
	`(-` + semverPre + `(\.` + semverPre + `)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

func validTagPattern(pattern string) bool {
	if pattern == "SEMVER" {
		return true
	}
	prefix, ok := strings.CutSuffix(pattern, "*")
	return ok && len(prefix) <= 200 && !strings.HasPrefix(prefix, "refs/") && validRef(prefix+"x")
}

func acceptsTag(pattern, ref string) bool {
	name, ok := strings.CutPrefix(ref, tagRefRoot)
	if !ok || !validRef(name) || !validRef(ref) || !validTagPattern(pattern) {
		return false
	}
	if pattern == "SEMVER" {
		return releaseTag.MatchString(name)
	}
	return strings.HasPrefix(name, strings.TrimSuffix(pattern, "*"))
}

// The approval pin keeps the filter. A delivery, observation and checkout
// always use the concrete tag, so two tags pointing at one commit are distinct.
func (s *triggerCheckout) bindRef(cfg, meta object) bool {
	if at(cfg, "pushFilter", "branches") != nil {
		if !acceptsPushBranch(cfg, field(meta, "ref")) {
			return false
		}
		s.ref = field(meta, "ref")
		return true
	}
	if cfg["tagPattern"] == nil {
		return true
	}
	ref := field(meta, "ref")
	if !acceptsTag(field(cfg, "tagPattern"), ref) {
		return false
	}
	s.ref = ref
	return true
}
