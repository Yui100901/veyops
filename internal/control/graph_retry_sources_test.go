package control

import "testing"

func TestGraphRetrySources(t *testing.T) {
	makePlan := func() object {
		return object{
			"sources":         []any{object{"id": "repo", "source": object{"repositoryId": "app", "commitSha": "first"}}},
			"workspaceSource": object{"kind": "HISTORICAL", "artifactId": "dir", "runId": "origin", "fingerprint": "workspace"},
			"artifactInputs":  []any{object{"source": "FIXED", "kind": "FILE", "key": "KEY", "artifactDefinitionId": "definition", "artifactId": "ver", "fingerprint": "content"}, object{"source": "CURRENT", "key": "BUILD"}},
		}
	}
	original := makePlan()
	if !sameRetrySources(original, makePlan()) {
		t.Fatal("same inputs rejected")
	}
	for name, change := range map[string]func(object){
		"wrong commit":                func(o object) { obj(at(items(o["sources"])[0], "source"))["commitSha"] = "moved" },
		"wrong workspace":             func(o object) { obj(o["workspaceSource"])["artifactId"] = "other" },
		"wrong workspace fingerprint": func(o object) { obj(o["workspaceSource"])["fingerprint"] = "new" },
		"missing version":             func(o object) { delete(obj(items(o["artifactInputs"])[0]), "artifactId") },
		"wrong version fingerprint":   func(o object) { obj(items(o["artifactInputs"])[0])["fingerprint"] = "new" },
		"wrong current key":           func(o object) { obj(items(o["artifactInputs"])[1])["key"] = "OTHER" },
		"additional source":           func(o object) { o["sources"] = append(items(o["sources"]), object{"id": "unseen"}) },
	} {
		prior := makePlan()
		change(prior)
		if sameRetrySources(prior, original) {
			t.Error(name)
		}
	}
	if sameRetrySources(object{"sources": "broken"}, object{"sources": []any{}}) {
		t.Fatal("malformed history accepted")
	}
}
