package flowruntime

import (
	"errors"
	"reflect"
	"testing"
)

func TestEnqueueStopsOnReplayAndIncompleteNodeSet(t *testing.T) {
	for _, c := range []struct {
		name           string
		counts         []int
		inserted, fail bool
	}{
		{"run replay", []int{0}, false, false}, {"nodes committed", []int{1, 3}, true, false}, {"partial seed", []int{1, 2}, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			i := 0
			ok, err := enqueue(func(command) (int, error) {
				if i >= len(c.counts) {
					return 0, errors.New("unexpected write")
				}
				n := c.counts[i]
				i++
				return n, nil
			}, "postgres", 3)
			if ok != c.inserted || (err != nil) != c.fail || i != len(c.counts) {
				t.Fatalf("writes=%d inserted=%t error=%v", i, ok, err)
			}
		})
	}
}

func TestFinishedReleaseBindsEachServerToItsOwnEvidence(t *testing.T) {
	r := releaseResult{Status: "SUCCESS", ServiceID: "web", Targets: []targetResult{
		{ServerID: "a", DeploymentID: "v1a", Status: "SUCCESS", ArtifactInstanceID: "image"},
		{ServerID: "b", DeploymentID: "v1b", Status: "SUCCESS", ArtifactInstanceID: "image"},
	}}
	h := releaseResult{ServiceID: "web", HealthStatus: "HEALTHY", Targets: []targetResult{{ServerID: "b", DeploymentID: "v1b"}, {ServerID: "a", DeploymentID: "v1a"}}}
	f := Finish{ServiceID: "web", ServerIDs: []string{"a", "b"}, ArtifactIDs: []string{"image"}, Result: r, Health: &h}
	if got := verifyFinish(f); got != "OK" {
		t.Fatal(got)
	}
	h.Targets[0].DeploymentID = "v1a"
	if got := verifyFinish(f); got != "HEALTH" {
		t.Fatal(got)
	}
	f.Result.Targets = f.Result.Targets[:1]
	if got := verifyFinish(f); got != "RELEASE" {
		t.Fatal(got)
	}
}

func TestRoutingAndWorkspaceRecovery(t *testing.T) {
	nodes := []Node{{"start", "START", ""}, {"cond", "CONDITION", "TRUE"}, {"a", "BUILD", ""}, {"b", "BUILD", ""}, {"end", "END", ""}}
	edges := []Edge{{"start", "cond", ""}, {"cond", "a", "TRUE"}, {"cond", "b", "FALSE"}, {"b", "end", ""}, {"a", "end", ""}}
	s, err := Select(nodes, edges)
	if err != nil || !reflect.DeepEqual(s.Selected, []string{"start", "cond", "a", "end"}) || !reflect.DeepEqual(s.Incoming["end"], []int{4}) {
		t.Fatal(s, err)
	}
	if Available("frontend", []string{"frontend/dist"}) || Available("frontend", []string{""}) || !Available("frontend", []string{"frontend-v2"}) {
		t.Fatal("workspace isolation")
	}
	if got := Outcome([]string{"SUCCESS", "CANCELLED", "SKIPPED"}, true, false, false); got != (State{"CANCELLED", true}) {
		t.Fatal(got)
	}
}
