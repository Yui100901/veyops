package control

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Reuse the resource validation fixture after version 1 was restored. Draft
// entries can follow a new publication, but live bindings require preflight.
func testPublicationRules(t *testing.T, q *request, project string, call func(string, object, int) object) {
	t.Helper()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := q.exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	rev := object{"expectedRevision": 2}
	// An enabled downstream rule can mention this flow twice. Only its name
	// belongs in the response, and only once.
	insert := func(id, flow, name, config string, enabled int) {
		exec("insert into execution_graph_triggers(id,project_id,flow_id,version,name,kind,config_json,enabled,created_by,created_at,updated_at) values(?,?,?,1,?,'UPSTREAM',?,?,'u',0,0)", id, project, flow, name, config, enabled)
	}
	insert("live", "start", "Beta", `{"upstreamFlowId":"start","tag":"not-public"}`, 1)
	insert("other", "next", "Alpha", `{"upstreamFlowId":"start"}`, 1)
	insert("locked", "start", "Pinned", `{"followLatest":false,"unpublished":true}`, 0)
	insert("gone", "absent", "Removed", `{"unpublished":true}`, 0)
	exec("update execution_graph_triggers set config_json=? where id='trigger'", `{"unpublished":true,"nested":{"value":"keep"}}`)
	var saved string
	if err := q.row("select draft_json from execution_graphs where project_id=?", project).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	draft, err := unmarshalGraph(saved)
	if err != nil {
		t.Fatal(err)
	}
	findObject(items(at(draft, "canvas", "nodes")), "id", "start")["name"] = "Renamed"
	exec("update execution_graphs set draft_json=? where project_id=?", encode(draft), project)
	impact := call("publication-impact", rev, 201)
	changed := items(at(impact, "data", "flows"))
	if len(changed) != 1 || at(changed[0], "change") != "CHANGED" || !reflect.DeepEqual(at(changed[0], "triggers"), []any{"Alpha", "Beta"}) || strings.Contains(encode(impact), "not-public") {
		t.Fatal(impact)
	}
	call("publish", rev, 409)
	var versions int
	if err = q.row("select count(*) from execution_graph_versions where graph_id='g'").Scan(&versions); err != nil || versions != 1 {
		t.Fatal(versions, err)
	}
	// A mixed deployment must delegate live rules to one owner. The new
	// native run routes must also forward the original body without starting
	// another local run. Authentication still runs before reaching the proxy.
	var proxied []string
	q.api.SharedGraph = &SharedPlanGraph{Proxy: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body object
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil || body["expectedRevision"] != float64(2) {
			t.Fatalf("forwarded body: %v / %v", body, e)
		}
		proxied = append(proxied, r.URL.Path)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"data":{"accepted":true}}`))
	})}
	call("publish", rev, 202)
	call("flows/start/run", rev, 202)
	call("flows/start/run-defaults", rev, 202)
	call("runs/"+uuid.NewString()+"/cancel", rev, 202)
	call("runs/"+uuid.NewString()+"/nodes/gate/decision", rev, 403)
	if len(proxied) != 4 {
		t.Fatal(proxied)
	}
	q.api.SharedGraph = nil
	exec("delete from execution_graph_triggers where enabled=1 and project_id=?", project)
	call("publish", rev, 201)
	call("publish", rev, 201)
	var config string
	for id, want := range map[string]int{"trigger": 2, "locked": 1, "gone": 1} {
		var version int
		if err := q.row("select version,config_json from execution_graph_triggers where id=?", id).Scan(&version, &config); err != nil || version != want {
			t.Fatal(id, version, err)
		}
		values, err := parseObject(config)
		if err != nil || values["unpublished"] != (want == 1) || id == "trigger" && at(values, "nested", "value") != "keep" {
			t.Fatal(id, values, err)
		}
	}
}

func TestChangedGraphFlows(t *testing.T) {
	flow := func(id string) object { return object{"id": id, "name": id} }
	prior := object{"flows": []any{flow("removed"), flow("stable"), flow("changed")}}
	next := object{"flows": []any{flow("new"), object{"id": "changed", "name": "new name"}, flow("stable")}}
	got := changedGraphFlows(prior, next, map[string][]string{"removed": {"scheduled"}})
	want := []object{
		{"id": "new", "name": "new", "change": "ADDED", "triggers": []string{}},
		{"id": "changed", "name": "new name", "change": "CHANGED", "triggers": []string{}},
		{"id": "removed", "name": "removed", "change": "REMOVED", "triggers": []string{"scheduled"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}
