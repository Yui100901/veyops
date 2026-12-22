package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/modules"
	"github.com/go-chi/chi/v5"
)

func (f *nodeFixture) resourceProject(name string) string {
	f.t.Helper()
	return field(f.create("projects", object{"slug": name, "name": name, "workspace": workspaceOptions{}}), "id")
}

func TestProjectWorkspace(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		legacy := f.get("projects/" + f.project + "/workspace")
		if at(legacy, "workspace", "flows") != true || at(legacy, "workspace", "delivery") != true {
			t.Fatal(legacy)
		}
		id := f.resourceProject("cold-room")
		p := "projects/" + id
		for _, table := range []string{"execution_graphs", "services", "environments", "repositories", "project_environment_sets"} {
			f.count(t, table+" where project_id=?", 0, id)
		}
		f.api("GET", p+"/execution-graph", nil, 409)
		f.api("GET", p+"/delivery-context", nil, 409)
		f.api("POST", p+"/repositories", object{}, 409)
		f.api("POST", "projects", object{"name": "conflict", "slug": "conflict", "workspace": workspaceOptions{}, "initialCanvas": "EMPTY"}, 400)
		f.api("POST", "projects", object{"name": "conflict", "slug": "conflict", "workspace": workspaceOptions{}, "services": []object{{"name": "App", "slug": "app"}}}, 400)
		f.count(t, "projects where slug='conflict'", 0)
		update := func(rev int, enabled bool, status int) object {
			t.Helper()
			return obj(f.api("PUT", p+"/workspace", object{"expectedRevision": rev, "workspace": workspaceOptions{Flows: enabled}}, status))
		}
		update(1, true, 200)
		if next := update(1, true, 200); at(next, "workspace", "revision") != float64(2) {
			t.Fatal(next)
		}
		f.count(t, "execution_graphs where project_id=?", 1, id)
		if len(items(at(f.get(p+"/execution-graph"), "draft", "canvas", "nodes"))) != 0 {
			t.Fatal("sample graph created")
		}
		g := f.graph()
		g.base = p + "/execution-graph"
		g.publish(pairedGraph("MANUAL", "API"))
		rule := g.request("POST", "/triggers", object{"name": "start", "flowId": "auto", "kind": "API", "enabled": true}, 201)
		run := g.request("POST", "/flows/auto/run-defaults", object{"version": 1, "idempotencyKey": "history"}, 201)
		if run["outcome"] != "STARTED" || field(run, "runId") == "" {
			t.Fatal(run)
		}
		update(1, false, 409)
		update(2, false, 200)
		f.api("GET", g.base, nil, 409)
		f.api("POST", g.base+"/flows/auto/run-defaults", object{"version": 1, "idempotencyKey": "bypass"}, 409)
		f.count(t, "execution_graph_triggers where id=? and enabled=0", 1, rule["id"])
		update(3, true, 200)
		if graph := g.request("GET", "", nil, 200); graph["publishedVersion"] != float64(1) || len(items(at(graph, "draft", "canvas", "nodes"))) != 6 {
			t.Fatal(graph["publishedVersion"])
		}
		if prior := g.request("GET", "/runs/"+field(run, "runId"), nil, 200); prior["status"] != "SUCCESS" {
			t.Fatal(prior)
		}
		f.count(t, "execution_graphs where project_id=?", 1, id)
		f.count(t, "execution_flow_runs where project_id=?", 1, id)
		f.api("GET", p+"/delivery-context", nil, 409)
		f.api("DELETE", p, nil, 200)
		archived := findObject(items(f.api("GET", "projects/archived", nil, 200)), "id", id)
		f.api("POST", p+"/restore", object{"archivedAt": 1}, 409)
		f.api("POST", p+"/restore", object{"archivedAt": archived["archivedAt"]}, 200)
		f.count(t, "execution_flow_runs where project_id=?", 1, id)
	})
}

func TestProjectReferencesAreLocal(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		f.devicePost("nodes/"+f.s+"/reports", token, climateMessage("sensor", now(), 27, 50), 200)
		a, b := f.resourceProject("project-a"), f.resourceProject("project-b")
		base := func(p string) string { return "projects/" + p + "/workspace/resources" }
		ref := newResourceRef("NODE", f.s)
		manual := f.create(base(a), object{"ref": ref})
		id := field(manual, "id")
		if v := f.create(base(a), object{"ref": ref}); v["id"] != id {
			t.Fatal(v)
		}
		grant := func(p, k string) string {
			return f.issueProjectGrant(p, grantTerms{Subject: "u", Ref: ref, Capability: nodeCapabilityRef{"climate.report", 1}, Purpose: "READ", Fields: []string{k}})
		}
		first, second := grant(a, "temperature"), grant(b, "humidity")
		if strings.Contains(encode(f.get(first+"/data")), "humidity") || strings.Contains(encode(f.get(second+"/data")), "temperature") {
			t.Fatal("fields crossed")
		}
		links := items(f.get(base(b))["items"])
		if len(links) != 1 || at(links[0], "source") != "GRANT" || at(links[0], "otherProjects") != float64(1) {
			t.Fatal(links)
		}
		path := base(a) + "/" + id
		f.api("POST", base(b)+"/"+id+"/preview-unlink", object{}, 404)
		preview := func() object { return obj(f.api("POST", path+"/preview-unlink", object{}, 200)) }
		old := preview()
		grant(a, "humidity")
		f.api("POST", path+"/unlink", object{"expectedImpact": old["impact"]}, 409)
		next := preview()
		if len(items(next["grants"])) != 2 || next["otherProjects"] != float64(1) {
			t.Fatal(next)
		}
		f.api("POST", path+"/unlink", object{"expectedImpact": next["impact"]}, 200)
		f.api("GET", first+"/data", nil, 403)
		if !strings.Contains(encode(f.get(second+"/data")), "humidity") {
			t.Fatal("lost other grant")
		}
		f.count(t, "project_resource_links where project_id=?", 0, a)
		f.count(t, "project_resource_grants where project_id=? and status='ACTIVE'", 1, b)
		f.count(t, "nodes where id=? and state='ACTIVE'", 1, f.s)
		f.api("DELETE", "projects/"+b, nil, 200)
		f.api("GET", second+"/data", nil, 403)
		f.count(t, "project_resource_links where project_id=?", 1, b)
		archived := findObject(items(f.api("GET", "projects/archived", nil, 200)), "id", b)
		f.api("POST", "projects/"+b+"/restore", object{"archivedAt": archived["archivedAt"]}, 200)
		f.get(second + "/data")
	})
}

func TestProjectWithoutDelivery(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		api := f.q.api
		var err error
		api.Plan, err = modules.Resolve("core,access,resources,projects,nodes,telemetry")
		if err != nil {
			t.Fatal(err)
		}
		r := chi.NewRouter()
		api.Register(r, nil, "resource-only")
		f.router = r
		p := f.create("projects", object{"name": "device", "slug": "device"})
		id := field(p, "id")
		if at(p, "workspace", "flows") != false || at(p, "workspace", "delivery") != false {
			t.Fatal(p)
		}
		f.count(t, "execution_graphs where project_id=?", 0, id)
		f.create("projects/"+id+"/workspace/resources", object{"ref": newResourceRef("NODE", f.s)})
		f.issueProjectGrant(id, grantTerms{Subject: "u", Ref: newResourceRef("NODE", f.s), Purpose: "READ", Capability: nodeCapabilityRef{"climate.report", 1}, Fields: []string{"temperature"}})
		f.api("PUT", "projects/"+id+"/workspace", object{"workspace": workspaceOptions{Flows: true}, "expectedRevision": 1}, 409)
		for _, suffix := range []string{"delivery-context", "execution-graph", "repositories", "services"} {
			if w := f.call(t, "GET", "projects/"+id+"/"+suffix, nil, nil); w.Code != 404 && w.Code != 405 {
				t.Fatal(suffix, w.Code)
			}
		}
	})
}
