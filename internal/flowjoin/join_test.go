package flowjoin

import (
	"bytes"
	"strings"
	"testing"
)

func TestJoinSelectedParents(t *testing.T) {
	for _, test := range []struct {
		name    string
		parents []Parent
		want    Decision
	}{
		{"entry", nil, Decision{State: "ready"}},
		{"two successful", []Parent{{Status: "SUCCESS"}, {Status: "SUCCESS"}}, Decision{State: "ready"}},
		{"wait for second", []Parent{{Status: "SUCCESS"}, {Status: "WAITING"}}, Decision{State: "wait"}},
		{"failed beside busy", []Parent{{Status: "RUNNING"}, {ID: "right", Status: "FAILED"}}, Decision{State: "skip", Parent: "right"}},
		{"continue", []Parent{{Status: "FAILED", Continue: true}}, Decision{State: "ready"}},
		{"condition cannot continue", []Parent{{ID: "left", Status: "FAILED", When: "TRUE", Continue: true}}, Decision{State: "skip", Parent: "left"}},
		{"selected partial", []Parent{{Status: "PARTIAL_FAILED", When: "PARTIAL_SUCCESS", Match: "PARTIAL_SUCCESS"}}, Decision{State: "ready"}},
		{"partial mismatch", []Parent{{ID: "x", Status: "SUCCESS", When: "PARTIAL_SUCCESS"}}, Decision{State: "skip", Parent: "x"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := Evaluate(test.parents); got != test.want {
				t.Fatal(got)
			}
		})
	}
	var out bytes.Buffer
	if err := Serve(strings.NewReader("[{\"Status\":\"RUNNING\"}]\n[{\"Status\":\"SUCCESS\"}]\n"), &out); err != nil || out.String() != "{\"state\":\"wait\"}\n{\"state\":\"ready\"}\n" {
		t.Fatal(out.String(), err)
	}
}
