package graphdraft

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestTemplatesMatchTypeScript(t *testing.T) {
	for _, name := range []string{"MINIMAL_CI_CD", "COMPLETE_CI_CD"} {
		t.Run(name, func(t *testing.T) {
			b, e := os.ReadFile("testdata/" + name + ".json")
			if e != nil {
				t.Fatal(e)
			}
			var expected Object
			if e = json.Unmarshal(b, &expected); e != nil {
				t.Fatal(e)
			}
			raw, e := Template(name, "DOCKER_IMAGE", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
			if e != nil {
				t.Fatal(e)
			}
			// Replace random IDs with the corresponding IDs in the independently compiled TS fixture.
			actual, _ := json.Marshal(raw["canvas"])
			fresh := raw["canvas"].(Object)
			canvas := expected["canvas"].(Object)
			for i, r := range list(fresh, "nodes") {
				actual = []byte(strings.ReplaceAll(string(actual), str(r.(Object), "id"), str(list(canvas, "nodes")[i].(Object), "id")))
			}
			var native Object
			if e = json.Unmarshal(actual, &native); e != nil {
				t.Fatal(e)
			}
			got, e := Compile(native, true)
			if e != nil {
				t.Fatal(e)
			}
			if !reflect.DeepEqual(got, expected) {
				t.Fatal("native canvas, selected nodes, edge order, settings or end nodes differ from TS")
			}
			// Both workspaces and multiple repositories are data on the selected start; the compiler must preserve them.
			starts := list(native, "endpoints")
			selected := str(starts[1].(Object), "startId")
			for _, r := range list(native, "nodes") {
				n := r.(Object)
				if str(n, "id") == selected {
					n["start"] = Object{"sources": []any{Object{"id": "a"}, Object{"id": "b"}}, "execution": Object{"serverIds": []any{"first", "second"}}, "workspaceRebuild": true}
				}
			}
			updated, e := Compile(native, true)
			if e != nil {
				t.Fatal(e)
			}
			flows := list(updated, "flows")
			if len(flows) != 3 || len(list(list(flows[1].(Object), "nodes")[0].(Object)["start"].(Object), "sources")) != 2 {
				t.Fatal("lost selected entry inputs")
			}
		})
	}
}
func TestRejectInvalidRoutes(t *testing.T) {
	raw, _ := Template("MINIMAL_CI_CD", "DIRECTORY", "")
	c := raw["canvas"].(Object)
	nodes := list(c, "nodes")
	c["edges"] = append(list(c, "edges"), Object{"from": nodes[2].(Object)["id"], "to": nodes[1].(Object)["id"]})
	if _, e := Compile(c, true); e == nil {
		t.Fatal("accepted cycle")
	}
	def, e := Compile(c, false)
	if e != nil || len(list(def, "flows")) != 1 {
		t.Fatalf("incomplete draft lost its unaffected entry: %v", e)
	}
}
