package graphdraft

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

const dtoExampleID = "9ac1f3c7-e37e-45cf-b017-82013028febc"

func dtoExample() Object {
	return Object{
		"model": "FLOW_V2",
		"nodes": []any{
			Object{"id": "start", "name": "开始", "type": "START", "start": Object{
				"execution": Object{"serverIds": []any{dtoExampleID}},
				"sources":   []any{Object{"id": "src", "repositoryId": dtoExampleID, "ref": Object{"kind": "BRANCH", "value": "main"}}},
				"environmentEntries": []any{
					Object{"kind": "SET", "environmentSetId": ""},
					Object{"kind": "FILE", "sourceId": "src", "path": "app/.env"},
					Object{"kind": "VARIABLE", "key": "KEY", "credentialId": dtoExampleID},
				},
			}},
			Object{"id": "work", "name": "执行", "type": "FUNCTION", "operation": "SHELL", "shell": Object{"timeout": 7200}},
			Object{"id": "end", "name": "完成", "type": "END", "finish": Object{
				"artifacts":          []any{Object{"artifactDefinitionId": dtoExampleID}},
				"workspaceRetention": "KEEP_ON_FAILURE",
			}},
		},
		"edges":     []any{Object{"from": "start", "to": "work"}, Object{"from": "work", "to": "end"}},
		"endpoints": []any{Object{"startId": "start", "endId": "end"}},
		"templates": []any{Object{"id": "example", "name": "操作", "type": "LOG", "referenceName": "FUNCTION-WORK"}},
	}
}

func TestDraftFieldsIgnoresClientProjection(t *testing.T) {
	c := dtoExample()
	d := Object{"canvas": c, "flows": []any{Object{"id": "forged"}}}
	normalized, err := DraftFields(d)
	if err != nil {
		t.Fatal(err)
	}
	item := list(normalized, "nodes")[1].(Object)
	if item["referenceName"] != "function-work-2" || item["operation"] != "SHELL" || item["type"] != "FUNCTION" {
		t.Fatalf("unexpected editable node: %v", item)
	}
	if list(c, "nodes")[1].(Object)["referenceName"] != nil {
		t.Fatal("mutated authored canvas")
	}
	again, err := DraftFields(Object{"canvas": normalized})
	if err != nil || !reflect.DeepEqual(normalized, again) {
		t.Fatalf("unstable normalization: %v", err)
	}
	compiled, err := Compile(normalized, false)
	if err != nil || len(list(compiled, "flows")) != 1 || list(compiled, "flows")[0].(Object)["id"] != "start" {
		t.Fatal(err, compiled)
	}
	// A draft with an unfinished path is still editable. No submitted
	// projection is used to fill in missing edges.
	c["edges"] = []any{}
	normalized, err = DraftFields(d)
	if err != nil {
		t.Fatal(err)
	}
	if def, err := Compile(normalized, false); err != nil || len(list(def, "flows")) != 0 {
		t.Fatal(err, def)
	}
}

func TestDraftDTORejectsInvalidFields(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		change     func(c, s, n, e Object)
	}{
		{"extra field", "canvas.nodes.1.shell", func(_, _, n, _ Object) { n["shell"].(Object)["private-marker"] = "hidden" }},
		{"wrong scalar type", "canvas.nodes.1.shell.timeout", func(_, _, n, _ Object) { n["shell"].(Object)["timeout"] = "12" }},
		{"null scalar", "canvas.nodes.1.shell.timeout", func(_, _, n, _ Object) { n["shell"].(Object)["timeout"] = nil }},
		{"fraction", "canvas.nodes.1.position.x", func(_, _, n, _ Object) { n["position"] = Object{"x": 0.1, "y": 0} }},
		{"oversized", "canvas.nodes.1.shell.timeout", func(_, _, n, _ Object) { n["shell"].(Object)["timeout"] = 7201 }},
		{"unknown operation", "canvas.nodes.1.operation", func(_, _, n, _ Object) { n["operation"] = "PUBLISH" }},
		{"missing operation", "canvas.nodes.1.operation", func(_, _, n, _ Object) { delete(n, "operation") }},
		{"NUL name", "canvas.nodes.1.name", func(_, _, n, _ Object) { n["name"] = "before\x00after" }},
		{"empty name", "canvas.nodes.1.name", func(_, _, n, _ Object) { n["name"] = "　\ufeff" }},
		{"invalid model", "canvas.model", func(c, _, _, _ Object) { c["model"] = "v3" }},
		{"duplicate target", "canvas.nodes.0.start.execution.serverIds.1", func(_, s, _, _ Object) { s["execution"] = Object{"serverIds": []any{dtoExampleID, dtoExampleID}} }},
		{"invalid UUID", "canvas.nodes.0.start.execution.serverId", func(_, s, _, _ Object) {
			s["execution"] = Object{"serverId": strings.Replace(dtoExampleID, "45cf", "95cf", 1)}
		}},
		{"invalid artifact key", "canvas.nodes.0.start.artifacts.0.key", func(_, s, _, _ Object) {
			s["artifacts"] = []any{Object{"key": "bad", "artifactDefinitionId": dtoExampleID}}
		}},
		{"invalid finish policy", "canvas.nodes.2.finish.workspaceRetention", func(_, _, _, e Object) { e["workspaceRetention"] = "FOREVER" }},
		{"wrong environment shape", "canvas.nodes.0.start.environmentEntries.0", func(_, s, _, _ Object) { s["environmentEntries"] = []any{Object{"kind": "SET", "key": "APP"}} }},
		{"invalid environment discriminator", "canvas.nodes.0.start.environmentEntries.0.kind", func(_, s, _, _ Object) { s["environmentEntries"] = []any{Object{"kind": "unknown"}} }},
		{"oversized variable list", "canvas.nodes.0.start.environmentEntries", func(_, s, _, _ Object) { s["environmentEntries"] = make([]any, 41) }},
		{"nested array instead of case", "canvas.nodes.1.branch.cases.0", func(_, _, n, _ Object) { n["branch"] = Object{"cases": []any{[]any{}}} }},
		{"invalid template", "canvas.templates.0", func(c, _, _, _ Object) { c["templates"] = []any{nil} }},
		{"too many nodes", "canvas.nodes", func(c, _, _, _ Object) { c["nodes"] = make([]any, 501) }},
		{"too many edges", "canvas.edges", func(c, _, _, _ Object) { c["edges"] = make([]any, 1501) }},
		{"too many starts", "canvas.endpoints", func(c, _, _, _ Object) { c["endpoints"] = make([]any, 51) }},
		{"missing templates", "canvas.templates", func(c, _, _, _ Object) { delete(c, "templates") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := dtoExample()
			nodes := list(c, "nodes")
			tc.change(c, nodes[0].(Object)["start"].(Object), nodes[1].(Object), nodes[2].(Object)["finish"].(Object))
			var issue *Issue
			_, err := DraftFields(Object{"canvas": c})
			if !errors.As(err, &issue) || issue.Field != tc.path || strings.Contains(issue.Message, "private-marker") || strings.Contains(issue.Message, "hidden") {
				t.Fatalf("got %v for %s", err, tc.path)
			}
		})
	}
}

func TestDraftFieldsEnforceCanvasRules(t *testing.T) {
	for name, change := range map[string]func(Object){
		"duplicate template id":           func(c Object) { list(c, "templates")[0].(Object)["id"] = "work" },
		"obsolete ports":                  func(c Object) { list(c, "nodes")[0].(Object)["inputs"] = []any{} },
		"obsolete shell server":           func(c Object) { list(c, "nodes")[1].(Object)["shell"].(Object)["serverId"] = dtoExampleID },
		"conflicting environment sources": func(c Object) { list(c, "nodes")[0].(Object)["start"].(Object)["variables"] = []any{} },
		"misplaced finish":                func(c Object) { list(c, "nodes")[1].(Object)["finish"] = Object{} },
		"edge references template":        func(c Object) { list(c, "edges")[0].(Object)["to"] = "example" },
		"edge to start":                   func(c Object) { list(c, "edges")[1].(Object)["to"] = "start" },
		"duplicate edge":                  func(c Object) { c["edges"] = append(list(c, "edges"), list(c, "edges")[0]) },
		"duplicate start":                 func(c Object) { c["endpoints"] = append(list(c, "endpoints"), list(c, "endpoints")[0]) },
		"obsolete bindings":               func(c Object) { list(c, "endpoints")[0].(Object)["edgeSelections"] = Object{} },
	} {
		t.Run(name, func(t *testing.T) {
			c := dtoExample()
			change(c)
			d := Object{"canvas": c}
			if err := ValidateDraftDTO(d); err != nil {
				t.Fatal("must reach canvas checks", err)
			}
			if _, err := DraftFields(d); err == nil {
				t.Fatal("accepted invalid draft")
			}
		})
	}
}

func TestDraftFieldsCredentialsAndReservedNames(t *testing.T) {
	for _, o := range []Object{
		{"message": "ACCESS-token\u3000:\ufeffprivate-marker"},
		{"branch": Object{"cases": []any{Object{"id": "ok", "value": "safe", "label": "api_key=private-marker"}}}},
		{"switch": Object{"cases": []any{"safe", "secret=private-marker"}}},
		{"shell": Object{"command": "password=private-marker"}},
		{"build": Object{"installCommand": "APIKEY: private-marker"}},
		{"deploy": Object{"healthCheckCommand": "api-key=private-marker"}},
	} {
		c := dtoExample()
		o["id"], o["type"], o["name"] = "template", "LOG", "模板"
		c["templates"] = []any{o}
		if _, err := DraftFields(Object{"canvas": c}); err == nil || strings.Contains(err.Error(), "private-marker") {
			t.Fatalf("unsafe result: %v", err)
		}
	}
	c := dtoExample()
	n := list(c, "nodes")[1].(Object)
	n["referenceName"] = "cOnTeXt"
	n["shell"] = Object{"command": "secret=[REDACTED]"}
	valid, err := DraftFields(Object{"canvas": c})
	if err != nil {
		t.Fatal(err)
	}
	def, err := Compile(valid, true)
	if err != nil {
		t.Fatal(err)
	}
	var issue *Issue
	if !errors.As(ValidateReferences(def), &issue) || issue.Flow != "start" || issue.Node != "work" || issue.Field != "referenceName" {
		t.Fatal(issue)
	}
}

func TestLegacyDraftRemainsReadOnly(t *testing.T) {
	nodes := []any{Object{"id": "go", "type": "START", "name": "入口"}, Object{"id": "done", "type": "END", "name": "结束"}}
	edges := []any{Object{"from": "go", "to": "done"}}
	d := Object{"flows": []any{Object{"id": "main", "name": "历史", "nodes": nodes, "edges": edges}}}
	if err := ValidateDraftDTO(d); err != nil {
		t.Fatal(err)
	}
	if _, err := DraftFields(d); err == nil {
		t.Fatal("legacy flow accepted for editing")
	}
	PresentStored(d)
	c := d["canvas"].(Object)
	if _, err := CanvasFields(c); err != nil {
		t.Fatal(err)
	}
	if _, err := DraftFields(d); err == nil {
		t.Fatal("legacy projection was silently upgraded")
	}
}

func TestDraftIssueLocations(t *testing.T) {
	c := dtoExample()
	edge := list(c, "edges")[0].(Object)
	c["edges"] = append(list(c, "edges"), edge)
	_, err := DraftFields(Object{"canvas": c})
	var issue *Issue
	if !errors.As(err, &issue) || issue.Node != "start" || !reflect.DeepEqual(issue.Edge, edge) {
		t.Fatalf("expected duplicate connection: %+v", issue)
	}
	c = dtoExample()
	list(c, "nodes")[0].(Object)["contract"] = "PRESET"
	_, err = DraftFields(Object{"canvas": c})
	if !errors.As(err, &issue) || issue.Node != "start" || issue.Flow != "start" || issue.Field != "contract" || issue.Severity != "ERROR" || issue.Section != "execution" {
		t.Fatalf("expected start execution field: %+v", issue)
	}
}
