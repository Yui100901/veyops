package graphadvance

import "testing"

func TestAbsentTargetFact(t *testing.T) {
	flow := object{"model": "FLOW_V2"}
	for _, tc := range []struct {
		node     object
		fallback string
	}{
		{object{"type": "CONDITION", "condition": object{"targetFact": "OS", "value": "ubuntu"}}, "FALSE"},
		{object{"type": "CONDITION", "branch": object{"targetFact": "OS", "cases": []any{object{"id": "host", "value": "alpine"}}}}, "DEFAULT"},
		{object{"type": "SWITCH", "switch": object{"targetFact": "PACKAGE_MANAGER", "cases": []any{"apk"}}}, "DEFAULT"},
	} {
		plan := object{}
		snapshot := object{"simplified": plan, "inputs": object{"value": "ubuntu"}}
		if got, err := branch(flow, tc.node, snapshot); err != nil || got != "" {
			t.Fatalf("unresolved target selected %q: %v", got, err)
		}
		plan["targetFacts"] = object{}
		if got, err := branch(flow, tc.node, snapshot); err != nil || got != tc.fallback {
			t.Fatalf("unknown target returned %q: %v", got, err)
		}
	}
}
