package buildreport

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBoundedReports(t *testing.T) {
	s := Spec{Format: "JUNIT", Path: "out/tests.xml", Required: true}
	data := `<?xml version="1.0"?><testsuites><testsuite tests="9999"><testcase time="0.024" name="PRIVATE"/><testcase><skipped/></testcase></testsuite><testsuite><testcase time="2.5"><failure message="secret">PRIVATE</failure><error/></testcase><testcase><error/></testcase></testsuite></testsuites>`
	view := s.Parse([]byte(data))
	b, _ := json.Marshal(view)
	if !view.Valid() || view.Passed != 1 || view.Failed != 2 || view.Skipped != 1 || view.DurationMS != 2524 || view.FailedCases[0] != 3 || view.FailedCases[1] != 4 || strings.Contains(string(b), "PRIVATE") {
		t.Fatal(string(b))
	}
	for input, want := range map[string]string{
		"": "EMPTY", "<testsuite/>": "EMPTY", "<testsuite>": "INVALID", "<html/>": "INVALID",
		"<testsuite/><testsuite/>": "INVALID", `<testsuite><testcase time="NaN"/></testsuite>`: "INVALID",
		`<!DOCTYPE x SYSTEM "file:///nowhere"><testsuite/>`:                        "INVALID",
		"<testsuite>" + strings.Repeat("<x>", 33):                                  "LIMIT",
		"<testsuite>" + strings.Repeat("<testcase/>", MaxCases+1) + "</testsuite>": "LIMIT",
		strings.Repeat(" ", MaxBytes+1):                                            "LIMIT",
	} {
		got := s.Parse([]byte(input))
		if got.Issue != want || !got.Valid() {
			t.Errorf("length %d: %+v want %s", len(input), got, want)
		}
	}
	c := Spec{Format: "COBERTURA", Path: "out/coverage.xml"}
	view = c.Parse([]byte(`<coverage lines-covered="3" lines-valid="4" line-rate="0"><sources><source>/tmp/PRIVATE</source></sources></coverage>`))
	if !view.Valid() || view.Covered != 3 || view.Lines != 4 {
		t.Fatal(view)
	}
	for _, data := range []string{`<coverage/>`, `<coverage lines-covered="2" lines-valid="1"/>`, `<coverage lines-covered="1" lines-valid="-1"/>`} {
		if c.Parse([]byte(data)).Issue != "INVALID" {
			t.Fatal(data)
		}
	}
	if !(Specs{s, c}).Valid() || (Specs{s, s}).Valid() {
		t.Fatal("duplicate")
	}
	for _, bad := range []string{"../a.xml", "/a.xml", "a/../b.xml", "a//b.xml", "a:foo.xml", "c:\\file.xml", "foo.log", ".git/report.xml", "*.xml", "a/b.xml\n", "\x00foo.xml"} {
		if PathAllowed(bad) {
			t.Fatal(bad)
		}
	}
}
