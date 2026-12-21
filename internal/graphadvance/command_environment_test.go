package graphadvance

import (
	"testing"

	"github.com/Yui100901/veyops/internal/taskworker"
)

func TestRunCommandEnvironment(t *testing.T) {
	c := &commandSet{}
	run := execution{id: "member", project: "p", flow: "build", flowName: "build preview", version: 2, number: 17, environmentID: "test", route: &route{commands: c}}
	values := run.commandWorkspace().Variables
	if values["VEYOPS_TRIGGER_TYPE"] != "MANUAL" || values["VEYOPS_ENVIRONMENT_ID"] != "test" || values["VEYOPS_RUN_NUMBER"] != "17" || values["VEYOPS_FLOW_RUN_ID"] != "member" {
		t.Fatal(values)
	}
	for _, k := range []string{"VEYOPS_RUN_ID", "VEYOPS_GIT_REF", "VEYOPS_GIT_COMMIT_SHA", "VEYOPS_TRIGGER_COMMIT_SHA", "VEYOPS_UPSTREAM_RUN_ID"} {
		if _, ok := values[k]; ok {
			t.Fatalf("%s must be absent before workspace binding", k)
		}
	}
	c.History = &taskworker.GraphHistory{Sources: []taskworker.GraphHistorySource{{CommitSHA: "actual-a", RepositoryID: "repo1", Ref: "refs/tags/v1", Path: "main"}, {CommitSHA: "actual-b", Ref: "refs/heads/next", RepositoryID: "repo2", Path: "lib"}}}
	run.trigger = object{"kind": "WEBHOOK", "triggeredAt": float64(123), "ref": "refs/heads/main", "commitSha": "event", "eventId": "hook"}
	values = run.commandWorkspace().Variables
	for name, want := range map[string]string{"TRIGGER_TYPE": "WEBHOOK", "TRIGGER_COMMIT_SHA": "event", "TRIGGER_REF": "refs/heads/main", "TRIGGERED_AT": "123", "TRIGGER_EVENT_ID": "hook", "GIT_TAG": "v1", "GIT_COMMIT_SHA": "actual-a", "GIT_2_COMMIT_SHA": "actual-b", "GIT_2_REPOSITORY_ID": "repo2", "GIT_2_DIRECTORY": "lib", "GIT_1_REF": "refs/tags/v1"} {
		if values["VEYOPS_"+name] != want {
			t.Error(name, values)
		}
	}
	if _, ok := values["VEYOPS_GIT_BRANCH"]; ok {
		t.Fatal("tag interpreted as a branch")
	}
	run.id = "other"
	run.number = 18
	run.trigger = object{"kind": "UPSTREAM", "upstreamRunId": "member"}
	values = run.commandWorkspace().Variables
	if values["VEYOPS_TRIGGER_TYPE"] != "UPSTREAM" || values["VEYOPS_UPSTREAM_RUN_ID"] != "member" || values["VEYOPS_TRIGGER_EVENT_ID"] != "" || values["VEYOPS_RUN_NUMBER"] != "18" || values["VEYOPS_RUN_URL"] != "#/projects/p/execution-graph?run=other" || len(c.Workspace.Variables) != 0 {
		t.Fatal(values)
	}
}
