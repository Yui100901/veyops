package control

import "testing"

func TestGraphTriggerBindsEachTarget(t *testing.T) {
	input := func(pin string) object {
		return object{"source": "UPSTREAM", "sourceServerId": "source", "sourcePin": pin, "artifactDefinitionId": "file", "sourceFlowId": "producer"}
	}
	plan := func(server string, i object) *controlRunPlan {
		return &controlRunPlan{server: server, snapshot: object{"simplified": object{"artifactInputs": []any{i}}}}
	}
	readers := map[string]string{"source": "approved"}
	later := input("approved")
	plans := []*controlRunPlan{plan("first", input("approved")), plan("second", later)}
	original, err := triggerTargetBindings(plans, readers, true)
	if err != nil {
		t.Fatal(err)
	}
	before := selectionHash(original)
	later["artifactId"] = "new-upstream-version"
	same, err := triggerTargetBindings(plans, readers, true)
	if err != nil || selectionHash(same) != before {
		t.Fatal("per-event artifact should not invalidate the approved producer", err)
	}
	later["artifactDefinitionId"] = "different"
	changed, err := triggerTargetBindings(plans, readers, true)
	if err != nil || selectionHash(changed) == before {
		t.Fatal("second target was not bound", err)
	}
	later["sourcePin"] = "rotated"
	if _, err := triggerTargetBindings(plans, readers, true); err == nil {
		t.Fatal("second target used an unapproved source")
	}
}
