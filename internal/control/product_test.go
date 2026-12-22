package control

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/modules"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestProductRoutes(t *testing.T) {
	api := New(nil, false)
	all, _ := Modules("*")
	collect := func() []string {
		r := chi.NewRouter()
		api.Register(r, all, "test")
		var routes []string
		if err := chi.Walk(r, func(m, p string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			routes = append(routes, m+" "+p)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		slices.Sort(routes)
		return routes
	}
	legacy := collect()
	api.Plan, _ = modules.Resolve("")
	if got := collect(); !reflect.DeepEqual(got, legacy) {
		t.Fatalf("full product has %d vs %d migration handlers", len(got), len(legacy))
	}
	api.Plan, _ = modules.Resolve("core,access,resources,nodes,credentials,servers,monitor,ai")
	subset := collect()
	for _, r := range []string{"GET /api/v1/nodes", "GET /api/v1/modules", "GET /api/v1/service-monitors", "GET /api/v1/servers", "POST /api/v1/ai/chat"} {
		if !slices.Contains(subset, r) {
			t.Error("lost", r)
		}
	}
	for _, r := range subset {
		for _, disabled := range []string{"execution-graph", "/projects", "/deployments", "/access/run", "/logs/entries", "/commands/", "/node-actions", "graph-webhooks"} {
			if strings.Contains(r, disabled) {
				t.Error("still exposed", r)
			}
		}
	}
}
func TestProductIsolation(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		a := f.q.api
		p, err := modules.Resolve("core,access,resources,nodes,credentials,servers,monitor,ai")
		if err != nil {
			t.Fatal(err)
		}
		a.Plan = p
		router := chi.NewRouter()
		a.Register(router, nil, "test")
		f.router = router
		caps := f.get("modules")
		if !slices.Contains(items(caps["timers"]), any("SampleServices")) || slices.Contains(items(caps["timers"]), any("GraphTick")) {
			t.Fatal(caps)
		}
		for _, path := range []string{"projects/" + f.project + "/execution-graph/flows/start/run", "access/run", "commands/execute", "graph-webhooks/old", "node-actions/execute"} {
			if w := f.call(t, "POST", path, object{}, nil); w.Code != 404 {
				t.Fatal(path, w.Code)
			}
		}
		f.put(t, "insert into execution_graph_triggers(id,project_id,flow_id,version,name,kind,config_json,enabled,created_by,created_at,updated_at,next_at) values('timer',?,'start',1,'due','CRON',?,1,'u',0,0,1)", f.project, encode(object{"planPin": strings.Repeat("a", 64)}))
		if err = a.GraphTriggerSweep()(t.Context(), now()); err != nil {
			t.Fatal(err)
		}
		f.count(t, "execution_graph_triggers where id='timer' and next_at=1", 1)
		f.count(t, "execution_graph_trigger_events", 0)
		f.count(t, "execution_flow_runs", 0)
		if _, err = f.q.enqueueOperation(operationSubmission{kind: "GRAPH_MODULE"}); err == nil || !strings.Contains(err.Error(), "未启用") {
			t.Fatal(err)
		}
		turn := &chatTurn{mode: "CONFIRM"}
		turn.scope.Role = "ADMIN"
		_, tools := a.agentTools(turn)
		if tools[agentFlowTool] || tools[draftGraphTool] || tools["list_execution_flows"] || !tools["list_servers"] {
			t.Fatal(tools)
		}
		var call agentToolCall
		call.Function.Name = agentFlowTool
		if _, err = turn.dispatch(f.q, call); err == nil || !strings.Contains(err.Error(), "未启用") {
			t.Fatal(err)
		}
		f.count(t, "tasks", 0)
		// One real sampling pass, no SSH fingerprint and no configured project.
		id, loc := uuid.NewString(), uuid.NewString()
		f.put(t, "update servers set host_key_fingerprint=null where id=?", f.server)
		f.put(t, "insert into service_monitors(id,name,revision,runtime_name) values(?,'manual',1,'fixture')", id)
		f.put(t, "insert into service_log_sources(id,monitor_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until) values(?,?,?,'SYSTEMD',?,0,1,0,0,0,0)", loc, id, f.server, `{"kind":"SYSTEMD_UNIT","unit":"fixture.service"}`)
		if err = a.SampleServices(t.Context(), now()); err != nil {
			t.Fatal(err)
		}
		f.count(t, "service_monitor_observations where location_id=? and status='UNREACHABLE' and checked_at>0 and lease is null", 1, loc)
	})
}
