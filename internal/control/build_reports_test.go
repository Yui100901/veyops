package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestGraphReports(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		p := newPilotGraph(t, driver, location)
		other := uuid.NewString()
		p.host(t, other)
		p.worker(t)
		nodes := items(p.flow["nodes"])
		execution := obj(at(nodes[0], "start", "execution"))
		tests := object{"format": "JUNIT", "path": "test.xml", "required": true}
		coverage := object{"format": "COBERTURA", "path": "coverage.xml"}
		cfg := object{"reports": []object{tests, coverage}, "retry": object{"count": 1, "backoffSeconds": 1, "exitCodes": []int{75}, "safeToRepeat": true}}
		nodes[1] = object{"id": "log", "name": "verify", "type": "CHECK", "shell": cfg}
		const produce = `printf '%s' '<testsuite><testcase name="PRIVATE" time=".15"/><testcase><skipped/></testcase></testsuite>' >test.xml
printf '%s' '<coverage lines-covered="6" lines-valid="10"/>' >coverage.xml`
		cfg["command"] = `if [ ! -f test.xml ]; then echo '<testsuite><testcase><failure>PRIVATE</failure></testcase></testsuite>' >test.xml; exit 75; fi
` + produce
		first := p.run(t, "SUCCESS")
		reports := items(first["reports"])
		if len(reports) != 2 || at(reports[0], "attempt") != float64(2) || at(reports[0], "passed") != float64(1) || at(reports[0], "failed") != float64(0) || at(reports[0], "skipped") != float64(1) || at(reports[0], "durationMs") != float64(150) || at(reports[1], "covered") != float64(6) || at(reports[1], "serverId") != p.server || strings.Contains(encode(reports), "PRIVATE") {
			t.Fatal(reports)
		}
		p.count(t, "task_steps where result_json like '%PRIVATE%'", 0)
		history := func(id string, status int) object {
			return ruleResponse(t, p.call(t, "GET", "access/history/"+id, nil, nil), status)
		}
		if got := history(field(first, "id"), 200); encode(got["reports"]) != encode(reports) {
			t.Fatal(got["reports"])
		}
		cfg["command"] = strings.Replace(produce, `covered="6"`, `covered="8"`, 1)
		second := p.run(t, "SUCCESS")
		if prev := at(items(second["reports"])[1], "previousPercent"); prev != float64(60) {
			t.Fatal(second["reports"])
		}
		execution["serverId"] = other
		third := p.run(t, "SUCCESS")
		if report := items(third["reports"])[1]; at(report, "previousPercent") != nil || at(report, "serverId") != other {
			t.Fatal(report)
		}
		cfg["command"] = `echo '<testsuite><testcase name="PRIVATE"><failure message="password=PRIVATE"/></testcase></testsuite>' >test.xml; exit 27`
		broken := p.run(t, "FAILED")
		res := items(broken["reports"])
		if len(res) != 2 || at(res[0], "failed") != float64(1) || at(res[1], "issue") != "MISSING" || strings.Contains(encode(res), "PRIVATE") {
			t.Fatal(res)
		}
		cfg["command"] = "echo invalid >test.xml; ln -s test.xml coverage.xml"
		invalid := p.run(t, "FAILED")
		res = items(invalid["reports"])
		if len(res) != 2 || at(res[0], "issue") != "INVALID" || at(res[1], "issue") != "UNSAFE" {
			t.Fatal(res)
		}
		cfg["command"] = "echo '<testsuite/>' >test.xml; ln test.xml alias; head -c 1048577 /dev/zero > coverage.xml"
		oversize := items(p.run(t, "FAILED")["reports"])
		if len(oversize) != 2 || at(oversize[0], "issue") != "UNSAFE" || at(oversize[1], "issue") != "LIMIT" {
			t.Fatal(oversize)
		}
		tests["required"] = false
		cfg["command"] = "if [ ! -f test.xml ]; then " + produce + "; exit 75; fi"
		out := p.run(t, "SUCCESS")
		if got := items(out["reports"]); len(got) != 2 || at(got[0], "issue") != "UNCHANGED" || at(got[1], "issue") != "UNCHANGED" {
			t.Fatal(got)
		}
		branch := func(id string) object {
			return object{"id": id, "type": "BUILD", "name": id, "build": object{"repoPath": id, "buildCommand": produce, "reports": []object{{"format": "JUNIT", "path": id + "/test.xml", "required": true}}}}
		}
		p.flow["nodes"] = []any{nodes[0], object{"id": "prepare", "type": "SHELL", "name": "directories", "shell": object{"command": "mkdir a b"}}, object{"id": "split", "type": "PARALLEL", "name": "parallel"}, branch("a"), branch("b"), object{"id": "join", "name": "join", "type": "JOIN"}, nodes[2]}
		edge := func(a, b string) object { return object{"from": a, "to": b} }
		p.flow["edges"] = []any{edge("start", "prepare"), edge("prepare", "split"), edge("split", "a"), edge("split", "b"), edge("a", "join"), edge("b", "join"), edge("join", "end")}
		parallel := items(p.run(t, "SUCCESS")["reports"])
		if len(parallel) != 2 || at(parallel[0], "nodeId") == at(parallel[1], "nodeId") {
			t.Fatal(parallel)
		}
		env := releaseEnvironment{ID: uuid.NewString(), ProjectID: p.project, Revision: uuid.NewString(), Name: "test", ServerIDs: []string{p.server}, FlowIDs: []string{"start"}}
		p.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceEnvironmentPrefix+env.ID, encode(env))
		scope := resourceScope{Restricted: true, Revision: uuid.NewString(), ProjectIDs: []string{p.project}, ServerIDs: env.ServerIDs, EnvironmentIDs: []string{env.ID}, HistoryEnvironmentIDs: []string{env.ID}}
		p.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceUserPrefix+"u", encode(scope))
		p.put(t, "update users set role='VIEWER'")
		if got := history(field(second, "id"), 200); at(items(got["reports"])[1], "previousPercent") != float64(60) {
			t.Fatal(got["reports"])
		}
		history(field(third, "id"), 404)
		p.put(t, "update execution_flow_runs set deleted_at=1 where id=?", first["id"])
		if got := history(field(second, "id"), 200); at(items(got["reports"])[1], "previousPercent") != nil {
			t.Fatal("archived baseline")
		}
		scope.HistoryEnvironmentIDs = nil
		p.put(t, "update system_settings set value_json=? where key=?", encode(scope), resourceUserPrefix+"u")
		history(field(second, "id"), 404)
		ruleResponse(t, p.call(t, "GET", p.base+"runs/"+field(second, "id"), nil, nil), 403)
	})
}
