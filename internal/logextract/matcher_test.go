package logextract

import (
	"strings"
	"testing"
	"time"
)

func TestBoundedMatcher(t *testing.T) {
	match, err := Compile(`temp=([^ ]+)`, "number")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"NaN", "1e400", "3x", "-Inf", "0x1p0", "[REDACTED]"} {
		if match.Match("temp="+v, time.Now().Add(MatchBudget)).Status != "INVALID" {
			t.Fatal(v)
		}
	}
	if match.Match(strings.Repeat("a", 9000), time.Now().Add(MatchBudget)).Status != "TOO_LONG" || match.Match("temp=25", time.Now().Add(-time.Second)).Status != "TIMEOUT" {
		t.Fatal("bounds")
	}
	if r := match.Match("temp=-25.7", time.Now().Add(MatchBudget)); r.Value != -25.7 {
		t.Fatal(r)
	}
	for _, s := range []string{"", "(", "(?=bad)", ".*", "(a)\\1", "a{1000}", "(x)(y)"} {
		if _, e := Compile(s, "number"); e == nil {
			t.Fatal(s)
		}
	}
	m, e := Compile("a{120}", "")
	if e != nil {
		t.Fatal(e)
	}
	if r := m.Match(strings.Repeat("a", 8000), time.Now().Add(MatchBudget)); r.Status != "TIMEOUT" {
		t.Fatal(r)
	}
}
