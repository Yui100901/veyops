package deliveryexec

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestGraphProfileIdentity(t *testing.T) {
	req := ProfileInput{ProjectID: "project", ServiceID: "service", FlowID: "start:release", GraphVersion: 3, Definition: json.RawMessage(`{"commands":["echo '<build>' && printf 完成"],"buildLocation":"TARGET"}`), Fields: []string{"target", "commands", "target"}}
	first, err := PlanProfile(req)
	if err != nil || first.ID != "93eca31c-0bce-8508-a2ac-dc890fbe55b3" || first.VersionID != "bb2ca214-4f36-810a-a47a-e8dcb674a8aa" || !slices.Equal(first.AuthoredFields, []string{"commands", "target"}) {
		t.Fatalf("invalid profile or version identity: %+v, %v", first, err)
	}
	req.Fields = []string{"commands", "target"}
	same, err := PlanProfile(req)
	if err != nil || same.ID != first.ID {
		t.Fatal("same authored fields changed profile")
	}
	req.GraphVersion++
	next, err := PlanProfile(req)
	if err != nil || next.VersionID == first.VersionID {
		t.Fatal("changed graph version reused the profile")
	}
}
