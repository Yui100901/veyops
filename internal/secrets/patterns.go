package secrets

import (
	"bytes"
	"sort"
	"strings"
)

// RedactionPatterns includes raw and shell-escaped forms, longest first.
func RedactionPatterns(values map[string]string) [][]byte {
	set := map[string]bool{}
	escape := strings.NewReplacer("\\", "\\\\", "'", "\\'", "\n", "\\n", "\r", "\\r", "\t", "\\t", "\b", "\\b", "\f", "\\f", "\v", "\\v", "\x1b", "\\E")
	for _, s := range values {
		if s != "" {
			for _, x := range []string{s, strings.ReplaceAll(s, "'", "'\\''"), strings.ReplaceAll(s, "'", "'\"'\"'"), escape.Replace(s)} {
				set[x] = true
			}
		}
	}
	var out [][]byte
	for s := range set {
		out = append(out, []byte(s))
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) == len(out[j]) {
			return bytes.Compare(out[i], out[j]) < 0
		}
		return len(out[i]) > len(out[j])
	})
	return out
}
