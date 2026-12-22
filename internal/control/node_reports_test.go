package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
)

func climateMessage(msg string, at int64, temp, humidity float64) object {
	return object{"capability": object{"key": "climate.report", "version": 1}, "messageId": msg, "observedAt": at, "data": object{"temperature": temp, "humidity": humidity}}
}
func (f *nodeFixture) devicePost(path, token string, body object, status int) object {
	f.t.Helper()
	resp := f.call(f.t, "POST", path, body, map[string]string{"Authorization": "Bearer " + token})
	var o object
	if resp.Code != status || json.Unmarshal(resp.Body.Bytes(), &o) != nil {
		f.t.Fatalf("device %s = %d want %d: %.400s", path, resp.Code, status, resp.Body)
	}
	if len(token) > 0 && strings.Contains(resp.Body.String(), token) {
		f.t.Fatal("leaked token")
	}
	return obj(o["data"])
}
func TestNodeReports(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		sensor, other := f.device("sensor", "01"), f.device("sensor", "02")
		token := f.identity(sensor, "climate.report", "REPORT", "ISSUE")
		path := "nodes/" + sensor
		endpoint := path + "/reports"
		series := func() object { return obj(items(f.get(endpoint)["series"])[0]) }
		if s := series(); s["freshness"] != "NEVER" || s["data"] != nil {
			t.Fatal(s)
		}
		at := now() - 500
		sample := climateMessage("m1", at, 23.6, 48)
		f.api("POST", endpoint, sample, 401)
		f.devicePost("nodes/"+other+"/reports", token, sample, 401)
		for i, change := range []object{
			{"data": object{"temperature": 1, "humidity": 101}}, {"data": object{"temperature": "23.6", "humidity": 48}},
			{"data": object{"humidity": 10}}, {"data": object{"temperature": 1, "humidity": 48, "unit": "F"}},
			{"observedAt": at + 180000}, {"observedAt": at - reportRetention}, {"observedAt": 1.5}, {"extra": "bad"}, {"messageId": ""},
			{"capability": object{"key": "climate.report", "version": 1, "unit": "F"}},
		} {
			bad := climateMessage(fmt.Sprintf("bad-%d", i), at, 23.6, 48)
			for k, v := range change {
				bad[k] = v
			}
			f.devicePost(endpoint, token, bad, 400)
		}
		bad := climateMessage("v2", at, 22, 10)
		obj(bad["capability"])["version"] = 2
		f.devicePost(endpoint, token, bad, 403)
		f.count(t, "node_reports", 0)
		stale := climateMessage("old", at-620000, 22, 56)
		ack := f.devicePost(endpoint, token, stale, 200)
		if got := f.devicePost(endpoint, token, stale, 200); encode(got) != encode(ack) {
			t.Fatal("retry changed", got, ack)
		}
		f.devicePost(endpoint, token, climateMessage("old", at-620000, 23, 56), 409)
		f.devicePost(endpoint, token, climateMessage("older", at-680000, 21, 50), 200)
		if s := series(); s["freshness"] != "STALE" || s["observedAt"] != float64(at-620000) {
			t.Fatal(s)
		}
		f.devicePost(endpoint, token, sample, 200)
		late := f.devicePost(endpoint, token, climateMessage("late", at-20000, 22, 49), 200)
		if f.get(path)["lastContactAt"] != late["receivedAt"] {
			t.Fatal("last communication did not include the late packet")
		}
		if s := series(); s["freshness"] != "FRESH" || atValue(s, "humidity") != float64(48) || s["observedAt"] != float64(at) {
			t.Fatal(s)
		}
		f.count(t, "node_reports", 4)
		n := f.get(path)
		summary := items(n["summary"])
		if n["revision"] != float64(2) || len(summary) != 2 || obj(summary[0])["unit"] != "°C" || obj(summary[0])["value"] != 23.6 || obj(summary[1])["value"] != float64(48) || obj(summary[1])["unit"] != "%" {
			t.Fatal(summary, n["revision"])
		}
		if list := findObject(items(f.get("nodes")["items"]), "id", sensor); encode(list["summary"]) != encode(summary) {
			t.Fatal(list)
		}
		f.patch(path, object{"state": "PAUSED", "expectedRevision": 2})
		f.devicePost(endpoint, token, climateMessage("paused", at, 1, 2), 401)
		f.count(t, "node_reports", 4)
		f.patch(path, object{"state": "ACTIVE", "expectedRevision": 3})
		for _, role := range []string{"ADMIN", "OPERATOR", "VIEWER"} {
			f.put(t, "update users set role=? where id='u'", role)
			f.get(endpoint)
			f.api("POST", endpoint, sample, 401)
		}
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceUserPrefix+"u", encode(resourceScope{Restricted: true, Revision: "rev", ServerIDs: []string{f.server}}))
		denied := f.api("GET", endpoint, nil, 403)
		if strings.Contains(encode(denied), sensor) || strings.Contains(encode(denied), "humidity") {
			t.Fatal(denied)
		}
	})
}

func atValue(s object, key string) any { return obj(s["data"])[key] }

func TestNodeReportConcurrencyAndRetention(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		sensor := f.device("sensor", "01")
		token := f.identity(sensor, "climate.report", "REPORT", "ISSUE")
		path := "nodes/" + sensor + "/reports"
		start := now() - 900000
		var wg sync.WaitGroup
		for i := range 32 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				index := (i * 13) % 16
				v := climateMessage(fmt.Sprintf("m-%02d", index), start+int64(index/2), float64(index), 48)
				w := f.call(t, "POST", path, v, map[string]string{"Authorization": "Bearer " + token})
				if w.Code != 200 {
					t.Errorf("concurrent device POST: %d %s", w.Code, w.Body)
				}
			}()
		}
		wg.Wait()
		f.count(t, "node_reports", 16)
		params := fmt.Sprintf("?capability=climate.report&version=1&limit=3&from=%d&to=%d", start+1, start+5)
		cursor := ""
		n := 11
		for {
			v := f.get(path + params + "&cursor=" + url.QueryEscape(cursor))
			for _, item := range items(v["items"]) {
				if obj(item)["messageId"] != fmt.Sprintf("m-%02d", n) {
					t.Fatal(n, item)
				}
				n--
			}
			cursor = field(v, "nextCursor")
			if cursor == "" {
				break
			}
			f.api("GET", path+"?cursor="+url.QueryEscape(cursor), nil, 400)
		}
		if n != 1 {
			t.Fatal(n)
		}
		f.api("GET", path+"?from=200&to=100", nil, 400)
		f.api("GET", path+"?cursor=broken", nil, 400)
		check := func(want int) {
			t.Helper()
			v := f.get(path)
			latest := obj(items(v["series"])[0])
			if len(items(v["items"])) != want || atValue(latest, "temperature") != float64(15) || latest["freshness"] != "STALE" {
				t.Fatal(v)
			}
		}
		check(16)
		owner := func(context.Context, *sql.Tx) error { return errors.New("not lease owner") }
		if e := f.q.api.NodeReportSweep(owner)(t.Context(), start+reportRetention+6); e == nil {
			t.Fatal("pruning without lease")
		}
		check(16)
		owner = func(context.Context, *sql.Tx) error { return nil }
		if e := f.q.api.NodeReportSweep(owner)(t.Context(), start+reportRetention+6); e != nil {
			t.Fatal(e)
		}
		check(4)
		if e := f.q.api.NodeReportSweep(owner)(t.Context(), start+reportRetention+8); e != nil {
			t.Fatal(e)
		}
		check(0)
		if err := f.q.api.Database.Close(); err != nil {
			t.Fatal(err)
		}
		db, err := store.Open(t.Context(), driver, location, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		if err = db.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.q.api = New(db, false)
		r := chi.NewRouter()
		m, _ := Modules("*")
		f.q.api.Register(r, m, "restarted")
		f.router = r
		check(0)
		f.devicePost(path, token, climateMessage("restored", now(), 25, 55), 200)
		f.count(t, "node_reports", 1)
		f.count(t, "node_report_latest", 1)
	})
}

func TestNodeReportVersion(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		id := f.device("sensor", "01")
		path := "nodes/" + id
		token := f.identity(id, "climate.report", "REPORT", "ISSUE")
		f.devicePost(path+"/reports", token, climateMessage("first", now(), 23.6, 48), 200)
		c := climateDef()
		c["version"] = 2
		c["fields"] = []object{{"key": "temperature", "type": "number", "unit": "°F", "required": true, "label": "温度"}, {"key": "humidity", "type": "number", "unit": "%", "label": "湿度"}}
		f.create("node-capabilities", c)
		f.patch(path, object{"expectedRevision": 2, "bindings": []object{{"id": "climate.report", "version": 2}}})
		f.devicePost(path+"/reports", token, climateMessage("old", now(), 25, 49), 401)
		token = field(obj(f.api("POST", path+"/identities", object{"id": "climate.report", "version": 2, "purpose": "REPORT", "action": "ISSUE", "expectedRevision": 3}, 200)), "token")
		if v := obj(items(f.get(path)["summary"])[0]); v["value"] != nil || v["unit"] != "°F" || v["freshness"] != "NEVER" {
			t.Fatal(v)
		}
		sample := climateMessage("second", now(), 74.5, 0)
		obj(sample["capability"])["version"] = 2
		delete(obj(sample["data"]), "humidity")
		f.devicePost(path+"/reports", token, sample, 200)
		if v := obj(items(f.get(path)["summary"])[1]); v["value"] != nil || v["freshness"] != "FRESH" {
			t.Fatal(v)
		}
		v := f.get(path + "/reports?capability=climate.report&version=2")
		series := items(v["series"])
		if len(items(v["items"])) != 1 || len(series) != 2 || atValue(obj(series[0]), "temperature") != 74.5 || atValue(obj(series[1]), "temperature") != 23.6 || obj(series[1])["current"] != false {
			t.Fatal(v)
		}
		f.put(t, "update node_ingress_limits set hits=120,window_start=?", now()/60000)
		f.devicePost(path+"/reports", token, sample, 429)
	})
}
