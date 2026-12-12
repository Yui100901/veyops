package control

import (
	"strings"
	"testing"
)

func addGraphEnvironmentFile(cfg, flow object) {
	cfg["environmentEntries"] = []any{
		object{"kind": "VARIABLE", "key": "LATE", "value": "early"},
		object{"kind": "FILE", "sourceId": "a", "path": "./.env"},
		object{"kind": "VARIABLE", "key": "FINAL", "value": "final"},
	}
	shell := obj(at(findObject(items(flow["nodes"]), "type", "CHECK"), "shell"))
	shell["command"] = `test "$LATE" = "from-file" && test "$FINAL" = final && test "$SECRET" = "$(sed -n 's/^SECRET=//p' App/.env)" && test "$VEYOPS_PROJECT_SLUG" = graph-git && echo "$SECRET" && ` + field(shell, "command")
}

func TestGraphEnvironmentFilePolicy(t *testing.T) {
	cfg := object{"sources": []any{object{"id": "a", "repositoryId": "repo"}}, "environmentEntries": []any{object{"kind": "FILE", "sourceId": "a", "path": "./.env"}}}
	for _, in := range []graphStart{{triggerType: "UPSTREAM"}, {triggerType: "GIT_PUSH"}, {gitValidation: true}, {gitRule: &graphRule{}}} {
		if _, err := requestedGraphFiles(in, cfg); err == nil {
			t.Fatal("automatic file use accepted")
		}
	}
	plan, err := requestedGraphFiles(graphStart{}, cfg)
	if err != nil || plan.requests[0].path != ".env" {
		t.Fatal("unexpected file path", err)
	}
	pin := object{"repositoryId": "repo", "commitSha": strings.Repeat("a", 40)}
	git := []object{{"id": "a", "source": object{"repositoryId": "repo"}}}
	if _, err = plan.historyBindings(git, object{"sources": []any{pin, pin}}); err == nil {
		t.Fatal("ambiguous repository accepted")
	}
	resolved, err := plan.historyBindings(git, object{"sources": []any{pin}})
	if err != nil || len(resolved) != 1 || resolved[0]["selected"] != pin["commitSha"] {
		t.Fatal("historical Git commit not pinned")
	}
}
