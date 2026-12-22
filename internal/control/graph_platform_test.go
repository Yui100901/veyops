package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/graphadvance"
)

func TestGraphWindowsPreflight(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		f.q.api.GraphRunner = graphadvance.New(f.q.api.Database)
		nodes := items(at(items(f.def["flows"])[0], "nodes"))
		nodes[1] = object{"id": "log", "type": "BUILD", "name": "build", "build": object{"buildCommand": "make check"}}
		f.put(t, "update execution_graph_versions set definition_json=?", encode(f.def))
		path := "projects/" + f.project + "/execution-graph/flows/start/"
		input := object{"version": 1}
		preview := ruleResponse(t, f.call(t, "POST", path+"preview", input, nil), 201)
		f.put(t, "update servers set os_type='Microsoft Windows Server 2022 Datacenter'")
		for action, body := range map[string]object{"preview": input, "run-defaults": {"version": 1, "idempotencyKey": "unsupported"}, "run": {"version": 1, "expectedConfigurationHash": preview["configurationHash"], "idempotencyKey": "prior"}} {
			w := f.call(t, "POST", path+action, body, nil)
			if w.Code != 400 || !strings.Contains(w.Body.String(), "Windows") || !strings.Contains(w.Body.String(), "BUILD_TARGET") {
				t.Fatal(action, w.Code, w.Body)
			}
		}
		preflight := f.post(t, "/preflight", object{"name": "API", "flowId": "start", "kind": "API", "enabled": true, "version": 1}, 200)
		if preflight["eligible"] != false || !strings.Contains(encode(preflight), "Windows") {
			t.Fatal(preflight)
		}
		f.count(t, "tasks", 0)
		f.count(t, "execution_flow_runs", 0)
		f.put(t, "update servers set os_type='Linux Fixture'")
		linux := ruleResponse(t, f.call(t, "POST", path+"preview", input, nil), 201)
		if linux["configurationHash"] != preview["configurationHash"] {
			t.Fatal("legacy snapshot drift")
		}
	})
}
