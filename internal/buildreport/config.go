// Package buildreport validates the small set of workspace report formats
// supported by graph commands. Only typed, bounded summaries may be persisted.
package buildreport

import (
	"encoding/json"
	"regexp"
	"strings"
)

const MaxBytes = 1 << 20
const MaxCases = 10000

type Spec struct {
	Format   string `json:"format"`
	Path     string `json:"path"`
	Required bool   `json:"required"`
}

type Specs []Spec

var component = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.-]{0,119}$")

func PathAllowed(p string) bool {
	parts := strings.Split(p, "/")
	if len(p) > 300 || len(parts) > 16 || !strings.HasSuffix(p, ".xml") {
		return false
	}
	for _, v := range parts {
		if !component.MatchString(v) {
			return false
		}
	}
	return true
}

func (specs Specs) Valid() bool {
	if len(specs) == 0 || len(specs) > 2 {
		return false
	}
	for i, s := range specs {
		if (s.Format != "JUNIT" && s.Format != "COBERTURA") || !PathAllowed(s.Path) || i > 0 && (specs[0].Format == s.Format || specs[0].Path == s.Path) {
			return false
		}
	}
	return true
}

// Parallel builders own disjoint subdirectories. An output of another
// builder must not satisfy this builder's required report.
func (specs Specs) Under(dir string) bool {
	if dir == "" || dir == "." {
		return true
	}
	for _, s := range specs {
		if !strings.HasPrefix(s.Path, strings.TrimSuffix(dir, "/")+"/") {
			return false
		}
	}
	return true
}

func Decode(raw any) (Specs, bool) {
	var specs Specs
	data, err := json.Marshal(raw)
	if err != nil || json.Unmarshal(data, &specs) != nil {
		return nil, false
	}
	return specs, specs.Valid()
}

// FailedCases are one-based testcase positions. Names, stack traces, stdout,
// properties and XML attributes can all contain credentials or script output.
type Summary struct {
	Format      string `json:"format"`
	Required    bool   `json:"required"`
	Issue       string `json:"issue,omitempty"`
	Passed      int    `json:"passed"`
	Failed      int    `json:"failed"`
	Skipped     int    `json:"skipped"`
	DurationMS  int64  `json:"durationMs"`
	FailedCases []int  `json:"failedCases,omitempty"`
	Lines       int    `json:"lines"`
	Covered     int    `json:"covered"`
}

func (s Spec) Problem(reason string) Summary {
	return Summary{Format: s.Format, Required: s.Required, Issue: reason}
}

func (s Summary) Valid() bool {
	if s.Format != "JUNIT" && s.Format != "COBERTURA" {
		return false
	}
	switch s.Issue {
	case "MISSING", "UNSAFE", "LIMIT", "EMPTY", "INVALID", "UNAVAILABLE", "UNCHANGED":
		return len(s.FailedCases) == 0 && s.Passed == 0 && s.Failed == 0 && s.Skipped == 0 && s.Lines == 0 && s.Covered == 0 && s.DurationMS == 0
	case "":
	default:
		return false
	}
	if s.Format == "COBERTURA" {
		return s.Lines > 0 && s.Lines <= 100000000 && s.Covered >= 0 && s.Covered <= s.Lines && len(s.FailedCases) == 0 && s.Passed == 0 && s.Failed == 0 && s.Skipped == 0 && s.DurationMS == 0
	}
	total := s.Passed + s.Failed + s.Skipped
	if s.Lines != 0 || s.Covered != 0 || s.Passed < 0 || s.Passed > MaxCases || s.Failed < 0 || s.Failed > MaxCases || s.Skipped < 0 || s.Skipped > MaxCases || total <= 0 || total > MaxCases || s.DurationMS < 0 || s.DurationMS > MaxCases*86400000 || len(s.FailedCases) != min(20, s.Failed) {
		return false
	}
	prev := 0
	for _, n := range s.FailedCases {
		if n <= prev || n > total {
			return false
		}
		prev = n
	}
	return true
}
