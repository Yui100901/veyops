package control

import (
	"slices"
	"testing"
)

func checkArtifactRefs(t *testing.T, refs referenceList, want ...string) {
	t.Helper()
	var got []string
	for _, ref := range refs {
		if ref["resourceType"] == "ARTIFACT" {
			got = append(got, field(ref, "resourceId"))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("got artifact references %v, want %v", got, want)
	}
}

func TestRunAndTriggerArtifactReferences(t *testing.T) {
	start := object{"type": "START", "inputs": []any{object{"id": "legacy", "type": "ARTIFACT"}}}
	build, end := object{"type": "BUILD", "id": "b"}, object{"type": "END", "id": "e"}
	flow := object{"id": "f", "model": "FLOW_V2", "nodes": []any{start, build, end}}
	flows := map[string]object{"f": flow}
	values := object{"legacy": "old", "artifactId": "release", "artifact:web": "web", "artifact:def": "fallback",
		"workspaceArtifactId": "directory", "artifact:unused": "unused"}
	mappings := object{}
	for key, value := range values {
		mappings[key] = object{"source": "VALUE", "value": value}
	}
	check := func(want ...string) {
		t.Helper()
		var trigger, run referenceList
		trigger.triggerRefs(object{"flowId": "f"}, object{"parameterMappings": mappings}, flows)
		run.runRefs(object{"flowId": "f"}, object{"inputs": object{"parameters": values}}, flows)
		checkArtifactRefs(t, trigger, want...)
		checkArtifactRefs(t, run, want...)
	}
	check("old")
	config := object{"artifacts": []any{
		object{"source": "RUN_PARAMETER", "key": "web", "artifactDefinitionId": "named"},
		object{"source": "RUN_PARAMETER", "artifactDefinitionId": "def"},
		object{"source": "UPSTREAM", "key": "unused"},
	}, "release": object{"artifactSource": "RUN_PARAMETER"}}
	start["start"] = config
	check("fallback", "release", "web")
	flow["edges"] = []any{object{"from": "b", "to": "e"}}
	check("directory", "fallback", "release", "web")
	flow["nodes"] = []any{start, object{"type": "CHECKOUT"}, build, end}
	check("fallback", "release", "web") // Required workspaces aren't trigger parameters.
	config["sources"] = []any{object{"id": "src"}}
	check("directory", "fallback", "release", "web")
	mappings["artifact:web"] = object{"source": "UPSTREAM_OUTPUT", "fieldId": "web"}
	var trigger referenceList
	trigger.triggerRefs(object{"flowId": "f"}, object{"parameterMappings": mappings}, flows)
	checkArtifactRefs(t, trigger, "directory", "fallback", "release")
}

func TestScriptArtifactReferences(t *testing.T) {
	for _, kind := range []string{"SHELL", "CHECK", "FUNCTION"} {
		t.Run(kind, func(t *testing.T) {
			shell := object{"artifactPath": "   "}
			node := object{"id": "script", "type": kind, "shell": shell, "inputDefaults": object{"artifact": "default"}}
			if kind == "FUNCTION" {
				node["operation"] = "SHELL"
			}
			flow := object{"nodes": []any{node}, "inputBindings": object{
				"script": object{"artifact": object{"kind": "VALUE", "value": "bound"}},
			}}
			var refs referenceList
			refs.flowRefs(src("GRAPH", "RUNNABLE", "g"), flow, nil)
			checkArtifactRefs(t, refs)
			shell["artifactPath"] = "app.tar.gz"
			refs.flowRefs(src("GRAPH", "RUNNABLE", "g"), flow, nil)
			checkArtifactRefs(t, refs, "bound", "default")
		})
	}
}
