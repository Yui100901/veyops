package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/Yui100901/veyops/internal/graphdraft"
)

func TestEntryParameters(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		triggers := f.base
		f.base = "projects/" + f.project + "/execution-graph/flows/start/"
		flow := obj(items(f.def["flows"])[0])
		cfg := obj(at(items(flow["nodes"])[0], "start"))
		cfg["variables"] = []any{object{"key": "CHANNEL", "value": "qa"}}
		cfg["parameters"] = []any{
			object{"key": "MODE", "kind": "SELECT", "options": []any{"fast", "full"}, "required": true},
			object{"key": "SKIP", "kind": "BOOLEAN", "defaultValue": true},
			object{"key": "NOTE", "kind": "TEXT", "maxLength": 12, "defaultValue": "ok"},
			object{"key": "CHANNEL", "kind": "SELECT", "options": []any{"qa", "prod"}, "useVariable": true},
			object{"key": "LABEL", "kind": "TEXT"},
		}
		publish := func() {
			f.put(t, "update execution_graph_versions set definition_json=?", encode(f.def))
			f.put(t, "update execution_graphs set draft_json=?", encode(f.def))
		}
		publish()
		preview := func(params object, status int) object {
			t.Helper()
			return f.post(t, "preview", object{"version": 1, "inputs": object{"parameters": params}}, status)
		}
		for _, args := range []object{nil, {"input:MODE": "slow"}, {"input:MODE": "fast", "input:NOTE": strings.Repeat("中", 13)}, {"input:MODE": "fast", "input:SKIP": "false"}, {"input:MODE": "fast", "input:EXTRA": true}, {"input:MODE": "fast", "input:VEYOPS_RUN_ID": "spoof"}, {"input:MODE": "fast", "input:NOTE": nil}, {"input:MODE": "fast", "input:NOTE": "a\nb"}, {"input:MODE": "fast", "input:NOTE": "token=abcd"}, {"input:MODE": "fast", "artifact:BAD": f.project}} {
			preview(args, 400)
		}
		if d := f.post(t, "run-defaults", object{"version": 1, "idempotencyKey": "empty"}, 201); d["outcome"] != "NEEDS_CONFIRMATION" {
			t.Fatal(d)
		}
		args := object{"input:MODE": "full", "input:SKIP": false, "input:NOTE": ""}
		p := preview(args, 201)
		rows := items(at(p, "simplified", "runtimeInputs"))
		if len(rows) != 5 || at(rows[1], "value") != false || at(rows[2], "value") != "" || at(rows[3], "source") != "VARIABLE" || at(rows[3], "value") != "qa" || at(rows[4], "source") != "OMITTED" {
			t.Fatal(rows)
		}
		byDefault := preview(object{"input:MODE": "full"}, 201)
		defaults := items(at(byDefault, "simplified", "runtimeInputs"))
		if at(defaults[1], "value") != true || at(defaults[2], "value") != "ok" || p["configurationHash"] == byDefault["configurationHash"] {
			t.Fatal(defaults)
		}
		b := object{"version": 1, "inputs": object{"parameters": args}, "idempotencyKey": "parameter-test", "expectedConfigurationHash": byDefault["configurationHash"]}
		f.post(t, "run", b, 409)
		b["expectedConfigurationHash"] = p["configurationHash"]
		id := field(f.post(t, "run", b, 201), "id")
		view, err := f.q.graphRunDetail(f.project, id)
		if err != nil || encode(view["runtimeInputs"]) != encode(rows) {
			t.Fatal(err, view["runtimeInputs"])
		}
		var raw string
		if err := f.q.row("select inputs_json from execution_flow_runs where id=?", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		frozen, _ := parseObject(raw)
		var review releaseRequest
		review.captureSources(frozen)
		values := obj(at(frozen, "inputs", "parameters"))
		if values["SKIP"] != "false" || values["NOTE"] != "" || values["LABEL"] != nil || encode(review.RuntimeInputs) != encode(rows) {
			t.Fatal("frozen values diverged")
		}
		batch := f.post(t, "preview-targets", object{"version": 1, "inputs": object{"parameters": args}}, 201)
		if encode(at(items(batch["targets"])[0], "preview", "simplified", "runtimeInputs")) != encode(rows) {
			t.Fatal("batch parameters diverged")
		}
		f.base = triggers
		input := object{"name": "api", "kind": "API", "flowId": "start", "version": 1, "enabled": true}
		if r := f.post(t, "/preflight", input, 200); r["eligible"] != false {
			t.Fatal(r)
		}
		input["parameterMappings"] = object{"input:MODE": object{"source": "VALUE", "value": "fast"}, "input:SKIP": object{"source": "VALUE", "value": false}}
		if r := f.post(t, "/preflight", input, 200); r["eligible"] != true {
			t.Fatal(r)
		}
		if _, err := triggerArtifactParameters(flow, object{"input:MODE": object{"source": "EVENT", "value": "fast"}}); err == nil {
			t.Fatal("untrusted event binding")
		}
		f.base = "projects/" + f.project + "/execution-graph/flows/start/"
		cfg["variables"] = []any{object{"key": "CHANNEL", "value": "qa"}, object{"key": "NOTE", "value": "existing"}}
		publish()
		preview(args, 400)
	})
}

func TestEntryParameterValidation(t *testing.T) {
	for _, d := range []object{{"key": "PATH", "kind": "TEXT"}, {"key": "VEYOPS_GIT_TAG", "kind": "TEXT"}, {"key": "__proto__", "kind": "TEXT"}, {"key": "FLAG", "kind": "BOOLEAN", "defaultValue": "true"}, {"key": "FLAG", "kind": "SELECT", "options": []any{"prod", "prod"}}, {"key": "A", "kind": "TEXT", "defaultValue": "ok", "useVariable": true}} {
		if _, err := graphdraft.ReadRunParameters(object{"parameters": []any{d}}); err == nil {
			t.Fatal(d)
		}
	}
	config := object{"parameters": []any{object{"key": "FLAG", "kind": "BOOLEAN", "defaultValue": true}}}
	if err := resolveRunParameters(graphStart{}, config, object{"secretVariables": object{"FLAG": "cred"}}); err == nil {
		t.Fatal("secret shadow")
	}
	flow := object{"model": "FLOW_V2", "nodes": []any{object{"type": "START", "id": "s"}, object{"type": "CONDITION", "id": "cond", "condition": object{"parameterKey": "DEPLOY", "value": "true"}}, object{"type": "SHELL", "id": "deploy"}, object{"type": "END", "id": "e"}}, "edges": []any{object{"from": "s", "to": "cond"}, object{"from": "cond", "to": "deploy", "when": "TRUE"}, object{"from": "cond", "to": "e", "when": "FALSE"}, object{"from": "deploy", "to": "e"}}}
	for value, want := range map[string]int{"true": 1, "false": 0, "": 1} {
		env := object{}
		if value != "" {
			env["DEPLOY"] = value
		}
		got, err := graphadvance.ActiveInputs(flow, []any{object{"source": "RUN_PARAMETER", "consumerNodeId": "deploy"}}, env, nil)
		if err != nil || len(got) != want {
			t.Fatal(value, got, err)
		}
	}
}
