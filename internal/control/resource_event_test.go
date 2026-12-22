package control

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/Yui100901/veyops/internal/modules"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/google/uuid"
)

func eventOwner(context.Context, *sql.Tx) error { return nil }
func buttonMessage(key string, at int64) object {
	return object{"capability": object{"key": "climate.report", "version": 1}, "eventType": "device.button", "typeVersion": 1, "messageId": key, "observedAt": at, "data": object{"temperature": 22, "humidity": 50}, "level": "INFO"}
}
func TestResourceEvents(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		path := "nodes/" + f.s + "/events"
		f.q.api.Plan, _ = modules.Resolve("core,access,credentials,resources,nodes,https,events,projects")
		stamp := now() - 1000
		one := buttonMessage("first", stamp)
		f.api("POST", path, one, 401)
		ack := f.devicePost(path, token, one, 200)
		if encode(f.devicePost(path, token, one, 200)) != encode(ack) {
			t.Fatal("retry changed")
		}
		two := buttonMessage("second", stamp)
		f.devicePost(path, token, two, 200)
		two["level"] = "WARNING"
		f.devicePost(path, token, two, 409)
		two["eventType"] = "build.failed"
		f.devicePost(path, token, two, 400)
		f.count(t, "resource_events", 2)
		f.count(t, "resource_event_deliveries", 0)
		f.count(t, "node_reports", 0)
		f.count(t, "tasks", 0)
		first := f.get(path + "?limit=1&eventType=device.button")
		cursor := url.QueryEscape(field(first, "nextCursor"))
		rest := f.get(path + "?limit=1&eventType=device.button&cursor=" + cursor)
		if len(items(first["items"])) != 1 || len(items(rest["items"])) != 1 || at(items(first["items"])[0], "id") == at(items(rest["items"])[0], "id") {
			t.Fatal(first, rest)
		}
		f.api("GET", path+"?level=WARNING&cursor="+cursor, nil, 400)
		id := field(ack, "id")
		if e := f.get(path + "/" + id); e["traceId"] != ack["traceId"] || at(e, "source", "id") != f.s || at(e, "evidence", "protocol") != "HTTPS" {
			t.Fatal(e)
		}
		f.api("GET", "nodes/"+f.a+"/events/"+id, nil, 404)
		root := f.token
		viewer := f.grantAccount("watch", "VIEWER", f.project)
		g := grantTerms{Subject: "watch", Ref: newResourceRef("NODE", f.s), Capability: nodeCapabilityRef{"climate.report", 1}, Purpose: "READ", Fields: []string{"temperature"}}
		read := f.issueProjectGrant(f.project, g)
		g.Purpose = "SUBSCRIBE"
		sub := f.issueProjectGrant(f.project, g)
		f.token = viewer
		f.api("GET", path, nil, 403)
		f.api("GET", path+"/"+id, nil, 403)
		f.api("GET", sub+"/events", nil, 403)
		f.api("GET", read+"/event-subscriptions", nil, 403)
		wrong := strings.Replace(read, f.project, uuid.NewString(), 1)
		f.api("GET", wrong+"/events", nil, 403)
		f.api("GET", wrong+"/events/"+id, nil, 403)
		f.api("POST", strings.Replace(sub, f.project, uuid.NewString(), 1)+"/event-subscriptions", object{}, 403)
		if v := f.get(read + "/events/" + id); len(obj(v["data"])) != 1 || at(v, "data", "humidity") != nil {
			t.Fatal(v)
		}
		f.token = root
		if err := f.q.api.EventSweep(eventOwner)(t.Context(), now()+eventRetention+5000); err != nil {
			t.Fatal(err)
		}
		f.count(t, "resource_events", 0)
	})
}

func TestResourceEventOutbox(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		path := "nodes/" + f.s + "/events"
		root := f.token
		g := grantTerms{Ref: newResourceRef("NODE", f.s), Capability: nodeCapabilityRef{"climate.report", 1}, Purpose: "SUBSCRIBE", Fields: []string{"temperature"}}
		type watcher struct{ token, path, id string }
		subscribe := func(name string) watcher {
			f.token = root
			g.Subject = name
			key := f.grantAccount(name, "VIEWER", f.project)
			url := f.issueProjectGrant(f.project, g) + "/event-subscriptions"
			f.token = key
			input := object{"eventType": "device.button", "typeVersion": 1, "destination": "INBOX"}
			o := f.create(url, input)
			f.api("POST", url, input, 409)
			return watcher{key, url, field(o, "id")}
		}
		a, b := subscribe("client1"), subscribe("client2")
		f.token = root
		intentional := errors.New("forced transaction rollback")
		_, err := f.q.jobTransaction(func() (any, error) {
			_, e := f.q.publishResourceEvent(&resourceEvent{Source: g.Ref, Capability: g.Capability, Origin: "DEVICE", Key: "ghost", Occurred: now(), Received: now(), Type: "device.button", Level: "INFO", Live: true})
			if e != nil {
				t.Fatal(e)
			}
			return nil, intentional
		})
		if !errors.Is(err, intentional) {
			t.Fatal(err)
		}
		f.count(t, "resource_events", 0)
		f.count(t, "resource_event_deliveries", 0)
		f.devicePost(path, token, buttonMessage("press", now()), 200)
		f.count(t, "resource_event_deliveries", 2)
		fail := func(q *request, v resourceEvent, r object, at int64) (eventResult, error) {
			if r["id"] == b.id {
				if _, e := q.exec("insert into system_settings(key,value_json,updated_at) values('uncommitted','{}',1)"); e != nil {
					t.Fatal(e)
				}
				return eventResult{}, intentional
			}
			return applyEvent(q, v, r, at)
		}
		stamp := now()
		if e := f.q.api.eventSweep(eventOwner, fail)(t.Context(), stamp); e != nil {
			t.Fatal(e)
		}
		f.count(t, "system_settings where key='uncommitted'", 0)
		f.count(t, "resource_event_deliveries where status='DELIVERED' and attempts=1 and consumer_id=?", 1, a.id)
		f.count(t, "resource_event_deliveries where status='RETRY' and attempts=1 and reason<>''", 1)
		db, e := store.Open(t.Context(), driver, location, false)
		if e != nil {
			t.Fatal(e)
		}
		defer db.Close()
		after := New(db, false)
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				if e := after.EventSweep(eventOwner)(t.Context(), stamp+5000); e != nil {
					t.Error(e)
				}
			})
		}
		wg.Wait()
		f.count(t, "resource_event_deliveries where status='DELIVERED' and attempts=2 and consumer_id=?", 1, b.id)
		f.count(t, "resource_event_deliveries where status='DELIVERED' and attempts=1 and consumer_id=?", 1, a.id)
		f.token = b.token
		if got := obj(items(f.get(b.path + "/" + b.id + "/deliveries")["items"])[0]); at(got, "event", "data", "temperature") != float64(22) || at(got, "event", "data", "humidity") != nil {
			t.Fatal(got)
		}
		f.api("GET", a.path+"/"+a.id+"/deliveries", nil, 403)
		f.api("DELETE", b.path+"/"+b.id, nil, 200)
		f.token = root
		f.devicePost(path, token, buttonMessage("press-again", now()), 200)
		f.count(t, "resource_event_deliveries", 3)
		f.api("POST", strings.TrimSuffix(a.path, "/event-subscriptions")+"/revoke", object{"expectedRevision": 1}, 200)
		if e := after.EventSweep(eventOwner)(t.Context(), now()+1000); e != nil {
			t.Fatal(e)
		}
		f.count(t, "resource_event_deliveries where status='SUPPRESSED'", 1)
		f.token = a.token
		f.api("GET", a.path+"/"+a.id+"/deliveries", nil, 403)
	})
}
func TestResourceEventNotices(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		path := "nodes/" + f.s + "/events"
		sub := f.issueProjectGrant(f.project, grantTerms{Subject: "u", Ref: newResourceRef("NODE", f.s), Capability: nodeCapabilityRef{"climate.report", 1}, Purpose: "SUBSCRIBE"}) + "/event-subscriptions"
		f.create(sub, object{"eventType": "device.button", "typeVersion": 1, "destination": "NOTICE"})
		for _, msg := range []string{"live", "expired", "history"} {
			v := buttonMessage(msg, now())
			if msg == "expired" {
				v["observedAt"] = now() - eventLiveWindow - 1
			}
			if msg == "history" {
				v["historical"] = true
			}
			f.devicePost(path, token, v, 200)
		}
		at := now()
		for range 2 {
			if err := f.q.api.EventSweep(eventOwner)(t.Context(), at); err != nil {
				t.Fatal(err)
			}
		}
		f.count(t, "resource_events where origin='DEVICE' and live=1", 1)
		f.count(t, "resource_event_deliveries where status='DELIVERED'", 1)
		f.count(t, "resource_event_deliveries where status='SUPPRESSED'", 2)
		f.count(t, "operations_notices where event_key like 'resource-event/%'", 1)
		f.count(t, "tasks", 0)
	})
}
