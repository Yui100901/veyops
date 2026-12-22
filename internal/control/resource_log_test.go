package control

import (
	"github.com/google/uuid"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func logFrame(id, msg string) object {
	return object{"capability": object{"key": "plug.state", "version": 1}, "messageId": id, "level": "INFO", "message": msg, "observedAt": now()}
}
func TestResourceLogIngestion(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		token := f.addProperties()
		base := "nodes/" + f.a
		path := base + "/logs"
		rules := path + "/rules"
		spec := logRule{Name: "temperature", Capability: nodeCapabilityRef{"plug.state", 1}, Pattern: `temperature=([^ ]+)`, Output: "PROPERTY", Field: "temperature"}
		bad := spec
		bad.Pattern = "(broken"
		f.api("POST", rules, object{"spec": bad}, 400)
		bad = spec
		bad.Field = "apiKey"
		f.api("POST", rules, object{"spec": bad}, 400)
		bad = spec
		bad.Output = "script"
		f.api("POST", rules, object{"spec": bad}, 400)
		sample := object{"spec": spec, "sample": "temperature=26 password=hide", "sampleLevel": "INFO"}
		v := obj(f.api("POST", rules+"/preview", sample, 200))
		if at(v, "result", "value") != float64(26) || strings.Contains(encode(v), "hide") {
			t.Fatal(v)
		}
		f.count(t, "resource_log_rules", 0)
		rule := f.create(rules, object{"spec": spec})
		no := logFrame("plain", "healthy")
		f.api("POST", path, no, 401)
		f.devicePost(path, token, no, 200)
		start := f.get(path)
		f.devicePost(path, token, logFrame("invalid", "temperature=5c"), 200)
		f.devicePost(path, token, logFrame("over", strings.Repeat("a", 8193)), 200)
		r := logFrame("read", "temperature=26.5 authorization: Bearer auth-private password=super-private key="+token)
		ack := f.devicePost(path, token, r, 200)
		if encode(f.devicePost(path, token, r, 200)) != encode(ack) {
			t.Fatal("changed ack")
		}
		r["message"] = "temperature=20"
		f.devicePost(path, token, r, 409)
		after := path + "?after=" + url.QueryEscape(field(start, "after"))
		for range 2 {
			res := f.get(after)
			if len(items(res["items"])) != 3 || strings.Contains(encode(res), "private") || strings.Contains(encode(res), token) {
				t.Fatal("wrong count or redaction failure")
			}
		}
		f.api("GET", after+"&level=INFO", nil, 400)
		f.count(t, "node_reports", 0)
		f.count(t, "resource_log_matches", 4)
		f.count(t, "resource_log_entries where message like '%private%'", 0)
		if err := f.q.api.ExtractLogs(eventOwner)(t.Context(), now()); err != nil {
			t.Fatal(err)
		}
		f.count(t, "resource_log_entries", 4)
		for _, status := range []string{"INVALID", "TOO_LONG", "APPLIED", "UNMATCHED"} {
			f.count(t, "resource_log_matches where status=?", 1, status)
		}
		report := obj(items(f.get(base + "/reports")["items"])[0])
		if at(report, "data", "temperature") != 26.5 || !strings.Contains(field(obj(report["attributes"]), "source"), field(rule, "id")) || !strings.Contains(encode(report), field(ack, "id")) {
			t.Fatal(report)
		}
		f.count(t, "node_reports where live_json<>'[]'", 1)
		f.count(t, "tasks", 0)
		page := f.get(path + "?limit=2")
		before := url.QueryEscape(field(page, "before"))
		if len(items(page["items"])) != 2 || len(items(f.get(path + "?limit=2&before=" + before)["items"])) != 2 {
			t.Fatal(page)
		}
		f.count(t, "resource_log_matches", 4)
		root := f.token
		user := f.grantAccount("viewer", "VIEWER", f.project)
		g := grantTerms{Subject: "viewer", Ref: newResourceRef("NODE", f.a), Capability: spec.Capability, Purpose: "LOG"}
		permit := f.issueProjectGrant(f.project, g)
		f.token = user
		f.api("GET", path, nil, 403)
		f.api("POST", rules, object{"spec": spec}, 403)
		f.api("GET", permit+"/logs?nodeId="+f.b, nil, 403)
		if res := f.get(permit + "/logs"); len(items(res["items"])) != 4 || strings.Contains(encode(res), field(rule, "id")) {
			t.Fatal(res)
		}
		f.token = root
		f.api("POST", permit+"/revoke", object{"expectedRevision": 1}, 200)
		f.token = user
		f.api("GET", permit+"/logs", nil, 403)
		f.token = root
		if e := f.q.api.ExtractLogs(eventOwner)(t.Context(), now()+8*86400000); e != nil {
			t.Fatal(e)
		}
		f.count(t, "resource_log_entries", 0)
		f.count(t, "resource_log_matches", 0)
		f.count(t, "node_reports", 1)
	})
}
func TestResourceLogReplay(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		key := f.addProperties()
		path := "nodes/" + f.a + "/logs"
		rules := path + "/rules"
		f.devicePost(path, key, logFrame("backfill", "connection failed"), 200)
		spec := logRule{Name: "fault", Capability: nodeCapabilityRef{"plug.state", 1}, Pattern: "connection failed", Output: "EVENT", EventType: "log.connection", EventVersion: 1, Severity: "ERROR"}
		rule := f.create(rules, object{"spec": spec})
		replay := rules + "/" + field(rule, "id") + "/replay"
		for _, n := range []float64{1, 0} {
			if v := obj(f.api("POST", replay, object{"version": 1}, 200)); v["queued"] != n || v["live"] != false {
				t.Fatal(v)
			}
		}
		f.devicePost(path, key, logFrame("live", "connection failed"), 200)
		timed := spec
		timed.Pattern = "a{120}"
		timed.EventType = "log.timeout"
		f.create(rules, object{"spec": timed})
		f.devicePost(path, key, logFrame("big", strings.Repeat("a", 8000)), 200)
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				if e := f.q.api.ExtractLogs(eventOwner)(t.Context(), now()); e != nil {
					t.Error(e)
				}
			})
		}
		wg.Wait()
		f.count(t, "resource_log_matches where status='TIMEOUT'", 1)
		f.count(t, "resource_events where origin='LOG'", 2)
		f.count(t, "resource_events where origin='LOG' and live=1", 1)
		f.count(t, "resource_log_entries", 3)
		f.count(t, "node_reports", 0)
		f.api("POST", rules, object{"spec": spec, "id": rule["id"], "expectedVersion": 2}, 409)
		f.create(rules, object{"spec": spec, "id": rule["id"], "expectedVersion": 1})
		e := obj(items(f.get("nodes/" + f.a + "/events?eventType=log.connection&live=true")["items"])[0])
		if at(e, "evidence", "ruleId") != rule["id"] || at(e, "evidence", "ruleVersion") != float64(1) {
			t.Fatal(e)
		}
		row := obj(items(f.get(path + "?logId=" + field(obj(e["evidence"]), "logId"))["items"])[0])
		if at(items(row["matches"])[0], "resultId") != e["id"] {
			t.Fatal(row)
		}
		f.api("DELETE", rules+"/"+field(rule, "id"), nil, 200)
		f.devicePost(path, key, logFrame("later", "connection failed"), 200)
		if e := f.q.api.ExtractLogs(eventOwner)(t.Context(), now()); e != nil {
			t.Fatal(e)
		}
		f.count(t, "resource_events where origin='LOG'", 2)
	})
}
func TestResourceLogService(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		monitor, source := uuid.NewString(), uuid.NewString()
		f.put(t, "insert into service_monitors(id,name,revision,runtime_name) values(?,'test',1,'runtime')", monitor)
		f.put(t, "insert into service_log_sources(id,monitor_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease,lease_until) values(?,?,?,'SYSTEMD','{}',1,1,0,0,0,'lease',?)", source, monitor, f.server, now()+60000)
		path := "service-monitors/" + monitor
		rule := logRule{Name: "fault", Pattern: "connection failed", Output: "EVENT", EventType: "log.connection", EventVersion: 1, Severity: "ERROR"}
		f.create(path+"/logs/observations/rules", object{"spec": rule})
		rows, err := f.q.rows(f.q.sourceQuery()+" and l.id=?", source)
		if err != nil || len(rows) != 1 {
			t.Fatal(err)
		}
		s := sourceFrom(rows[0])
		p := sourcePage{Lines: []sourceLine{{Text: "connection failed password=hidden abc123", Stream: "stderr", At: now() - 100, Identity: "cursor1"}}}
		for range 2 {
			if ok, e := f.q.storeLogPage(s, "srv", "srv", p, map[string]string{"password": "abc123"}); e != nil || !ok {
				t.Fatal(ok, e)
			}
		}
		f.count(t, "service_log_entries", 1)
		if e := f.q.api.ExtractLogs(eventOwner)(t.Context(), now()); e != nil {
			t.Fatal(e)
		}
		got := f.get(path + "/logs/observations")
		if strings.Contains(encode(got), "hidden") || strings.Contains(encode(got), "abc123") || !strings.Contains(encode(got), "connection failed") {
			t.Fatal(got)
		}
		f.count(t, "resource_events where origin='LOG'", 1)
		f.count(t, "resource_log_entries", 1)
		f.count(t, "tasks", 0)
		f.put(t, "delete from service_log_entries where source_id=?", source)
		f.count(t, "resource_log_entries", 0)
		f.count(t, "resource_log_matches", 0)
	})
}
