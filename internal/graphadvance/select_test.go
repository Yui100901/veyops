package graphadvance

import (
	"errors"
	"reflect"
	"testing"
)

func TestFrozenBranches(t *testing.T) {
	simple := object{"model": "FLOW_V2"}
	condition := func(config object) object { return object{"id": "choice", "type": "CONDITION", "condition": config} }
	named := object{"id": "choice", "type": "CONDITION", "branch": object{"parameterKey": "ENV", "cases": []any{object{"id": "ship", "value": "prod"}}}}
	byIndex := object{"id": "choice", "type": "SWITCH", "switch": object{"cases": []any{"release", "test"}}}
	inputs := object{"inputs": object{"value": "release", "parameters": object{"ENV": "prod"}}}
	for _, tc := range []struct {
		label                string
		flow, node, snapshot object
		want                 string
		output               object
	}{
		{"input", simple, condition(object{"value": "release"}), inputs, "TRUE", object{"matched": true}},
		{"named", simple, named, inputs, "CASE:ship", object{"matched": true, "branchId": "CASE:ship"}},
		{"default", simple, named, object{"inputs": object{"parameters": object{"ENV": "dev"}}}, "DEFAULT", object{"matched": false, "branchId": "DEFAULT"}},
		{"missing", simple, named, object{"inputs": object{}}, "", nil},
		{"switch", simple, byIndex, inputs, "CASE:0", object{"matched": "CASE:0", "branchId": "CASE:a4d451ec23463726f72c43d64c710968f6b602cd653b4de8adee1b556240a829"}},
		{"legacy commit", object{}, condition(object{"key": "commitSha", "value": "FfAA"}), object{"inputs": object{}, "trigger": object{"commitSha": "ffaa"}}, "TRUE", object{"matched": true}},
		{"frozen facts", simple, condition(object{"targetFact": "arch", "value": "amd64"}), object{"simplified": object{"targetFacts": object{"arch": "arm64"}}}, "FALSE", object{"matched": false}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			match, err := branch(tc.flow, tc.node, tc.snapshot)
			if err != nil || match != tc.want {
				t.Fatal(match, err)
			}
			if match != "" {
				_, out := branchResult(tc.node, match)
				if !reflect.DeepEqual(out, tc.output) {
					t.Fatalf("got %v want %v", out, tc.output)
				}
			}
		})
	}
}

func TestRejectUnrecognizedWork(t *testing.T) {
	for _, n := range []object{
		{"type": "SHELL"}, {"type": "BUILD"}, {"type": "CHECKOUT"}, {"type": "DEPLOY_ARTIFACT"}, {"type": "SOURCE_REVIEW"},
		{"type": "APPROVAL", "approval": object{"releaseNodeId": "release"}},
		{"type": "FLOW_CALL", "flowId": "other"},
		{"type": "SWITCH", "switch": object{}, "condition": object{"cases": []any{"x"}}},
		{"type": "DELAY", "delaySeconds": 0.5}, {"type": "UNKNOWN"},
	} {
		n["id"] = "n"
		flow := object{"nodes": []any{object{"id": "s", "type": "START"}, n, object{"id": "e", "type": "END"}},
			"edges": []any{object{"from": "s", "to": "n"}, object{"from": "n", "to": "e"}}}
		if _, _, err := Select(flow, object{"inputs": object{"value": "x"}}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("accepted %v: %v", n, err)
		}
	}
}

func TestOnlySelectedDecisionsRequireInput(t *testing.T) {
	flow := object{"model": "FLOW_V2", "nodes": []any{
		object{"id": "s", "type": "START"},
		object{"id": "branch", "type": "CONDITION", "condition": object{"parameterKey": "MODE", "value": "manual"}},
		object{"id": "input", "type": "SWITCH", "switch": object{"cases": []any{"run"}}},
		object{"id": "e", "type": "END"},
	}, "edges": []any{
		object{"from": "s", "to": "branch"},
		object{"from": "branch", "to": "input", "when": "TRUE"},
		object{"from": "branch", "to": "e", "when": "FALSE"},
		object{"from": "input", "to": "e", "when": "CASE:0"},
		object{"from": "input", "to": "e", "when": "DEFAULT"},
	}}
	for mode, want := range map[string]string{"manual": "input", "auto": ""} {
		_, missing, err := Select(flow, object{"inputs": object{"parameters": object{"MODE": mode}}})
		if err != nil || missing != want {
			t.Fatalf("mode %s needs %q, want %q (%v)", mode, missing, want, err)
		}
	}
}
