package control

import (
	"strings"
	"sync"
	"testing"

	"github.com/Yui100901/veyops/internal/modules"
	"github.com/google/uuid"
)

func (f *nodeFixture) observationGrant(node, cap, purpose string, fields ...string) string {
	path := f.issueProjectGrant(f.project, grantTerms{Subject: "u", Purpose: purpose, Ref: newResourceRef("NODE", node), Capability: nodeCapabilityRef{cap, 1}, Fields: fields})
	return path[strings.LastIndex(path, "/")+1:]
}
func signalStep(id, kind string) object {
	return graphStep(id, kind, object{"resourceSignal": object{"ruleKey": "temperature", "queryId": "read", "title": "机房温度"}})
}
func readingStep(kind string, cfg object) object {
	return graphStep("read", kind, object{"resourceQuery": cfg})
}
func flowResult(run object, node string) object {
	return obj(findObject(items(run["nodes"]), "nodeId", node)["output"])
}

func temperatureGraph(cfg object) object {
	cases := conditionCases()
	cases["cases"] = append(items(cases["cases"]), object{"id": "error", "op": "QUALITY", "value": "FAILED"})
	return graphCanvas([]any{
		graphStep("start", "START"), readingStep("READ_PROPERTY", cfg),
		graphStep("route", "CONDITION", object{"reads": []any{refValue("value", "STEP", "number", "NUMBER", "ROUTE", "read")}, "branch": cases}),
		signalStep("hot", "OPEN_ALERT"), signalStep("normal", "RESOLVE_ALERT"), graphStep("absent", "LOG", object{"message": "missing"}), graphStep("old", "LOG", object{"message": "stale"}), graphStep("error", "LOG", object{"message": "failed"}), graphStep("end", "END"),
	}, []any{edge("start", "read"), edge("read", "route"), edge("route", "hot", "CASE:hot"), edge("route", "absent", "CASE:absent"), edge("route", "old", "CASE:old"), edge("route", "error", "CASE:error"), edge("route", "normal", "DEFAULT"),
		edge("hot", "end"), edge("normal", "end"), edge("absent", "end"), edge("old", "end"), edge("error", "end")}, []any{graphEnd("start", "end")})
}
func TestGraphTemperatureAlerts(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		grant := f.observationGrant(f.s, "climate.report", "READ", "temperature")
		cfg := object{"grantId": grant, "nodeId": f.s, "field": "temperature", "maxAgeSeconds": 60}
		g.publish(temperatureGraph(cfg))
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		run := func(key, want string) object {
			t.Helper()
			v := g.run("start", key, nil)
			if v["status"] != "SUCCESS" || at(v, "simplified", "location") != "PLATFORM" || at(findObject(items(v["nodes"]), "nodeId", want), "status") != "SUCCESS" {
				t.Fatal(key, v["nodes"])
			}
			return v
		}
		report := func(m object) { f.devicePost("nodes/"+f.s+"/reports", token, m, 200) }
		run("missing", "absent")
		stamp := now()
		report(climateMessage("past", stamp-61000, 44, 30))
		run("old", "old")
		bad := climateMessage("bad", stamp-15000, 48, 31)
		bad["quality"] = object{"temperature": "BAD"}
		report(bad)
		run("bad", "error")
		report(climateMessage("okay", stamp-12000, 30, 32))
		run("cool", "normal")
		f.count(t, "resource_alert_cycles", 0)
		f.count(t, "operations_notices", 0)
		report(climateMessage("hot", stamp-10000, 34, 33))
		first := run("open", "hot")
		if o := flowResult(first, "read"); o["unit"] != "°C" || o["number"] != float64(34) || o["quality"] != "GOOD" || o["freshness"] != "FRESH" || o["observedAt"] != float64(stamp-10000) {
			t.Fatal(o)
		}
		alert := field(flowResult(first, "hot"), "alertId")
		if alert == "" {
			t.Fatal(first["nodes"])
		}
		g.advance(field(first, "id"))
		if result := flowResult(run("duplicate", "hot"), "hot"); result["disposition"] != "DUPLICATE" || result["alertId"] != alert {
			t.Fatal(result)
		}
		report(climateMessage("higher", stamp-8000, 35, 34))
		if result := flowResult(run("ongoing", "hot"), "hot"); result["disposition"] != "ONGOING" || result["alertId"] != alert {
			t.Fatal(result)
		}
		f.count(t, "resource_alert_cycles where resolved_at is null", 1)
		f.count(t, "operations_notices", 1)
		report(climateMessage("normal", stamp-6000, 25, 35))
		last := run("resolve", "normal")
		if flowResult(last, "normal")["alertId"] != alert {
			t.Fatal(last)
		}
		f.count(t, "resource_alert_cycles where id=? and resolved_run=?", 1, alert, last["id"])
		opened := g.advance(field(first, "id"))
		if at(findObject(items(opened["nodes"]), "nodeId", "hot"), "alert", "resolvedRun") != last["id"] {
			t.Fatal(opened["nodes"])
		}
		inbox := f.get("notifications")
		if len(items(inbox["items"])) != 2 || !strings.Contains(encode(inbox), field(last, "id")) || !strings.Contains(encode(inbox), field(first, "id")) {
			t.Fatal(inbox)
		}
		f.count(t, "notification_mail", 0)
		report(climateMessage("again", stamp-1000, 40, 36))
		if flowResult(run("reopen", "hot"), "hot")["alertId"] == alert {
			t.Fatal("cycle was reused")
		}
		f.count(t, "resource_alert_cycles", 2)
		f.count(t, "tasks", 0)
	})
}

func TestGraphLogSignal(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		token := f.addProperties()
		grant := f.observationGrant(f.a, "plug.state", "LOG")
		cfg := object{"grantId": grant, "nodeId": f.a, "windowSeconds": 90, "limit": 3, "level": "ERROR", "contains": "overheat"}
		notice := signalStep("send", "NOTIFY")
		obj(notice["resourceSignal"])["title"] = "异常日志"
		def := graphCanvas([]any{graphStep("start", "START"), readingStep("QUERY_LOGS", cfg), notice, graphStep("end", "END")}, []any{edge("start", "read"), edge("read", "send"), edge("send", "end")}, []any{graphEnd("start", "end")})
		g.publish(def)
		log := func(id, level string, age int64) {
			msg := logFrame(id, "overheat password=log-test-secret")
			msg["level"], msg["observedAt"] = level, now()-age
			f.devicePost("nodes/"+f.a+"/logs", token, msg, 200)
		}
		log("old", "ERROR", 91000)
		log("info", "INFO", 0)
		if got := flowResult(g.run("start", "none", nil), "send"); got["disposition"] != "NO_MATCH" {
			t.Fatal(got)
		}
		log("one", "ERROR", 0)
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				result := g.run("start", uuid.NewString(), nil)
				if flowResult(result, "read")["number"] != float64(1) || strings.Contains(encode(result), "log-test-secret") {
					t.Error(result["nodes"])
				}
			})
		}
		wg.Wait()
		f.count(t, "operations_notices", 1)
		f.count(t, "resource_signal_receipts", 1)
		c := object{"scopeType": "NODE", "scopeId": f.a}
		preview := f.create("maintenance-windows/preview", c)
		c["revision"], c["startsAt"], c["endsAt"], c["reason"] = preview["revision"], now()-1000, now()+60000, "test"
		window := f.create("maintenance-windows", c)
		log("two", "ERROR", 0)
		muted := g.run("start", "muted", nil)
		if o := flowResult(muted, "send"); o["disposition"] != "MAINTENANCE" || o["delivered"] != float64(0) {
			t.Fatal(muted["nodes"])
		}
		g.advance(field(muted, "id"))
		f.create("maintenance-windows/"+field(window, "id")+"/end", object{})
		g.run("start", "retry", nil)
		f.count(t, "operations_notices", 1)
		log("three", "ERROR", 0)
		g.run("start", "fresh", nil)
		f.count(t, "operations_notices", 2)
		f.count(t, "notification_mail", 0)
	})
}

func TestGraphRecipientRevalidation(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		id := f.observationGrant(f.s, "climate.report", "READ", "temperature")
		reviewer := uuid.NewString()
		f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at)values(?,'recipient','x','VIEWER',0,0)", reviewer)
		permit := f.issueProjectGrant(f.project, grantTerms{Subject: reviewer, Purpose: "READ", Capability: nodeCapabilityRef{"climate.report", 1}, Ref: newResourceRef("NODE", f.s), Fields: []string{"temperature"}})
		signal := signalStep("notify", "NOTIFY")
		obj(signal["resourceSignal"])["recipientIds"] = []string{reviewer}
		cfg := object{"grantId": id, "nodeId": f.s, "field": "temperature"}
		graph := graphCanvas([]any{graphStep("start", "START"), readingStep("READ_PROPERTY", cfg), graphStep("wait", "DELAY", object{"delaySeconds": 60}), signal, graphStep("end", "END")}, []any{edge("start", "read"), edge("read", "wait"), edge("wait", "notify"), edge("notify", "end")}, []any{graphEnd("start", "end")})
		g.publish(graph)
		catalog := g.request("GET", "/catalog", nil, 200)
		if !strings.Contains(encode(catalog["queryGrants"]), reviewer) {
			t.Fatal("eligible recipient missing")
		}
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		for _, key := range []string{"deliver", "revoked"} {
			f.devicePost("nodes/"+f.s+"/reports", token, climateMessage(key, now(), 32, 30), 200)
			r := g.run("start", key, nil)
			if r["status"] != "WAITING" {
				t.Fatal(r["nodes"])
			}
			if key == "revoked" {
				f.api("POST", permit+"/revoke", object{"expectedRevision": 1}, 200)
			}
			f.put(t, "update execution_node_runs set started_at=started_at-61000 where run_id=? and node_id='wait'", r["id"])
			done := g.advance(field(r, "id"))
			if key == "deliver" && done["status"] != "SUCCESS" || key == "revoked" && done["status"] != "FAILED" {
				t.Fatal(key, done["nodes"])
			}
			f.count(t, "operations_notices where user_id=?", 1, reviewer)
			f.count(t, "operations_notices", 1)
		}
	})
}

func TestGraphQueryLimits(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		g := f.graph()
		grant := f.observationGrant(f.s, "climate.report", "READ", "temperature")
		cfg := object{"grantId": grant, "nodeId": f.s, "field": "temperature", "aggregate": "AVG", "limit": 2, "windowSeconds": 300}
		logGrant := f.observationGrant(f.s, "climate.report", "LOG")
		logs := object{"grantId": logGrant, "nodeId": f.s, "limit": 5, "windowSeconds": 30, "level": "WARN"}
		signal := signalStep("send", "NOTIFY")
		signal["resourceSignal"] = object{"title": "已测量", "ruleKey": "avg", "queryId": "measure"}
		def := graphCanvas([]any{graphStep("start", "START"), readingStep("QUERY_METRIC", cfg), graphStep("end", "END"), graphStep("log", "START"), graphStep("sample", "QUERY_LOGS", object{"resourceQuery": logs}), graphStep("done", "END"), graphStep("notify", "START"), graphStep("measure", "QUERY_METRIC", object{"resourceQuery": cfg}), signal, graphStep("sent", "END")},
			[]any{edge("start", "read"), edge("read", "end"), edge("log", "sample"), edge("sample", "done"), edge("notify", "measure"), edge("measure", "send"), edge("send", "sent")}, []any{graphEnd("start", "end"), graphEnd("log", "done"), graphEnd("notify", "sent")})
		other := uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at)values(?,'other','other','u',0,0)", other)
		remote := f.issueProjectGrant(other, grantTerms{Subject: "u", Ref: newResourceRef("NODE", f.s), Purpose: "READ", Capability: nodeCapabilityRef{"climate.report", 1}, Fields: []string{"temperature"}})
		invalid := func(c object, key string, v any) {
			t.Helper()
			orig, ok := c[key]
			c[key] = v
			w := g.call(t, "POST", g.base+"/validate", object{"definition": def}, nil)
			if w.Code != 400 && (w.Code != 201 || len(items(ruleResponse(t, w, 201)["issues"])) == 0) {
				t.Fatal(key, w.Body.String())
			}
			if ok {
				c[key] = orig
			} else {
				delete(c, key)
			}
		}
		invalid(cfg, "grantId", remote[strings.LastIndex(remote, "/")+1:])
		invalid(cfg, "nodeId", f.a)
		invalid(cfg, "field", "humidity")
		invalid(cfg, "limit", 101)
		invalid(logs, "windowSeconds", 86401)
		invalid(logs, "contains", "password=hidden")
		invalid(obj(signal["resourceSignal"]), "recipientIds", []string{"someone-else"})
		invalid(obj(signal["resourceSignal"]), "queryId", "sample")
		g.publish(def)
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		for i, temp := range []float64{99, 35, 25} {
			f.devicePost("nodes/"+f.s+"/reports", token, climateMessage(uuid.NewString(), now()-int64(10000-i*1000), temp, 30), 200)
		}
		plan, e := modules.Resolve("core,access,resources,nodes,projects,flows,telemetry")
		if e != nil {
			t.Fatal(e)
		}
		f.q.api.Plan = plan
		for _, id := range []string{"log", "notify"} {
			g.request("POST", "/flows/"+id+"/preview", object{"version": 2}, 400)
		}
		if run := g.run("start", "metric", nil); flowResult(run, "read")["number"] != float64(30) {
			t.Fatal(run["nodes"])
		}
		f.count(t, "operations_notices", 0)
	})
}
