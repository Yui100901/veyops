package control

import (
	"strings"
	"testing"
	"time"
)

func pairedGraph(sources ...string) object {
	return graphCanvas([]any{
		graphStep("auto", "START", object{"start": object{"allowedSources": sources}}),
		graphStep("event", "LOG", object{"message": "event"}), graphStep("finished", "END"),
		graphStep("other", "START"), graphStep("manual", "LOG", object{"message": "manual"}), graphStep("done", "END"),
	}, []any{edge("auto", "event"), edge("event", "finished"), edge("other", "manual"), edge("manual", "done")}, []any{graphEnd("auto", "finished"), graphEnd("other", "done")})
}

func TestEntrySources(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		g := newGraphFixture(t, driver, location)
		g.publish(pairedGraph("CRON", "WEBHOOK", "UPSTREAM"))
		for _, path := range []string{"preview", "preview-targets", "run-defaults", "run", "run-targets"} {
			b := object{"version": 2}
			if strings.HasPrefix(path, "run") {
				b["idempotencyKey"] = "key-" + path
				if path != "run-defaults" {
					b["expectedConfigurationHash"] = strings.Repeat("a", 64)
				}
			}
			g.request("POST", "/flows/auto/"+path, b, 403)
		}
		for _, k := range []string{"triggerType", "triggerRule", "source", "event", "allowedSources"} {
			g.request("POST", "/flows/auto/run-defaults", object{"version": 2, "idempotencyKey": "fake", k: "CRON"}, 400)
		}
		g.count(t, "execution_flow_runs", 0)
		g.count(t, "tasks", 0)
		if got := g.run("other", "legacy", nil); got["status"] != "SUCCESS" {
			t.Fatal(got)
		}
		g.request("POST", "/flows/other/run-defaults", object{"version": 2, "idempotencyKey": "legacy-defaults"}, 201)
		api := object{"flowId": "auto", "name": "API", "enabled": true, "kind": "API"}
		if v := g.request("POST", "/triggers/preflight", api, 200); v["eligible"] != false {
			t.Fatal(v)
		}
		g.request("POST", "/triggers", api, 403)
		hook := g.request("POST", "/triggers", object{"kind": "WEBHOOK", "flowId": "auto", "enabled": true, "name": "push", "webhookProtocol": "SIGNED"}, 201)
		path := strings.TrimPrefix(field(hook, "receivePath"), prefix)
		b := object{"ref": "refs/heads/main", "commitSha": strings.Repeat("a", 40)}
		result := ruleResponse(t, g.call(t, "POST", path, b, signedHook("sources", field(hook, "secret"), b, time.Now().Unix())), 202)
		if result["status"] != "QUEUED" {
			t.Fatal(result)
		}
		cron := g.request("POST", "/triggers", object{"kind": "CRON", "flowId": "auto", "enabled": true, "name": "timer", "cron": "*/5 * * * *", "timeZone": "UTC"}, 201)
		if e := g.q.api.GraphTriggerSweep()(t.Context(), int64(cron["nextAt"].(float64))); e != nil {
			t.Fatal(e)
		}
		g.count(t, "execution_flow_runs where flow_id='auto' and trigger_type in ('CRON','WEBHOOK')", 2)
	})
}

func TestSimulationNoEffects(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		grant := f.observationGrant(f.s, "climate.report", "READ", "temperature")
		graph := temperatureGraph(object{"grantId": grant, "nodeId": f.s, "field": "temperature"})
		obj(items(at(graph, "canvas", "nodes"))[0])["start"] = object{"allowedSources": []any{}}
		g.publish(graph)
		for quality, want := range map[string]string{"GOOD": "hot", "MISSING": "absent", "STALE": "old", "FAILED": "error"} {
			out := g.request("POST", "/flows/start/simulate", object{"version": 2, "samples": object{"read": object{"number": 32, "quality": quality}}}, 201)
			rows := items(out["nodes"])
			if findObject(rows, "id", "route")["match"] != "CASE:"+want || findObject(rows, "id", "normal")["status"] != "SKIPPED" || quality == "GOOD" && findObject(rows, "id", "hot")["status"] != "UNSUPPORTED" {
				t.Fatal(out)
			}
		}
		g.request("POST", "/flows/start/simulate", object{"version": 2, "samples": object{"hot": object{"status": "SUCCESS"}}}, 400)
		g.request("POST", "/flows/start/run-defaults", object{"version": 2, "idempotencyKey": "blocked"}, 403)
		for _, table := range []string{"tasks", "execution_flow_runs", "operations_notices", "resource_signal_receipts", "resource_alert_cycles", "node_action_targets"} {
			g.count(t, table, 0)
		}
	})
}

func TestEntryTightening(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		g := newGraphFixture(t, driver, location)
		def := noTargetGraph()
		g.publish(def)
		old := g.request("POST", "/flows/go/preview", object{"version": 2}, 201)
		run := g.run("go", "early", nil)
		start := obj(items(at(def, "canvas", "nodes"))[0])
		obj(start["start"])["allowedSources"] = []string{"RESOURCE_EVENT"}
		g.request("PUT", "/draft", object{"definition": def, "expectedRevision": 2}, 200)
		g.request("POST", "/publish", object{"expectedRevision": 3}, 201)
		g.request("POST", "/flows/go/run", object{"version": 2, "idempotencyKey": "old", "expectedConfigurationHash": old["configurationHash"]}, 403)
		g.request("POST", "/flows/go/run-defaults", object{"version": 3, "idempotencyKey": "new"}, 403)
		g.request("POST", "/runs/"+field(run, "id")+"/cancel", object{}, 201)
		g.count(t, "execution_flow_runs", 1)
		for value, want := range map[string]string{"slow": "TRUE", "fast": "FALSE"} {
			out := g.request("POST", "/flows/go/simulate", object{"version": 3, "inputs": object{"parameters": object{"input:MODE": value}}}, 201)
			if findObject(items(out["nodes"]), "id", "mode")["match"] != want || out["simulated"] != true {
				t.Fatal(out)
			}
		}
		remote := g.request("POST", "/flows/remote/simulate", object{"version": 3}, 201)
		if findObject(items(remote["nodes"]), "id", "compile")["status"] != "UNSUPPORTED" {
			t.Fatal(remote)
		}
		g.request("POST", "/flows/go/simulate", object{"version": 3, "event": object{"triggerType": "WEBHOOK"}}, 400)
		g.count(t, "execution_flow_runs", 1)
		g.count(t, "tasks", 0)
		g.count(t, "operations_notices", 0)
	})
}
