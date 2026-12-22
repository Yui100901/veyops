package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/coder/websocket"
	"github.com/google/uuid"
)

type peerSocket struct {
	t *testing.T
	*websocket.Conn
}

func (p peerSocket) send(o object) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 5*time.Second)
	defer cancel()
	if err := p.Write(ctx, websocket.MessageText, []byte(encode(o))); err != nil {
		p.t.Fatal(err)
	}
}
func (p peerSocket) read(kind string) object {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 6*time.Second)
	defer cancel()
	_, b, err := p.Read(ctx)
	if kind == "CLOSED" && err != nil {
		return nil
	}
	var o object
	if err != nil || json.Unmarshal(b, &o) != nil || o["type"] != kind {
		p.t.Fatalf("expected %s got %s %v", kind, b, err)
	}
	return o
}

func dialSocket(t *testing.T, srv *httptest.Server, path, token string, status int) peerSocket {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, r, e := websocket.Dial(ctx, "wss"+strings.TrimPrefix(srv.URL, "https")+path, &websocket.DialOptions{HTTPClient: srv.Client(), HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if r == nil || r.StatusCode != status || status == 101 && e != nil {
		t.Fatalf("handshake want %d got %v %v", status, r, e)
	}
	if c != nil {
		t.Cleanup(func() { _ = c.CloseNow() })
	}
	return peerSocket{t, c}
}

type clientFixture struct {
	key, secret, endpoint, path string
	hello                       object
}

func (f *actionFixture) socket(node, external string, capability string, purposes ...string) clientFixture {
	f.t.Helper()
	secret := uuid.NewString()
	k := f.create("credentials", object{"name": "key-" + external, "type": "API_KEY", "secret": object{"apiKey": secret}})
	ep := f.create("node-wss", object{"name": "socket-" + external, "credentialId": k["id"], "config": object{"externalId": external, "purposes": purposes}})
	id := field(ep, "id")
	var routes []routeSpec
	for _, p := range purposes {
		routes = append(routes, routeSpec{p, id, external, nil})
	}
	f.bindChannels(node, capability, routes...)
	hello := object{"type": "HELLO", "externalId": external, "protocolVersion": 1, "capabilities": []object{{"key": capability, "version": 1, "purposes": purposes}}}
	return clientFixture{field(k, "id"), secret, id, field(ep, "connectPath"), hello}
}

func TestWSSDevices(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		srv := httptest.NewTLSServer(f.q.api.DeviceListener())
		defer srv.Close()
		defer f.q.api.StopDeviceSockets()
		a := f.socket(f.a, "bulb-a", "power.set", "DISPATCH", "RECEIPT")
		b := f.socket(f.b, "bulb-b", "power.set", "DISPATCH", "RECEIPT")
		s := f.socket(f.s, "probe", "climate.report", "REPORT")
		dial := func(v clientFixture) peerSocket { return dialSocket(t, srv, v.path, v.secret, 101) }
		dialSocket(t, srv, a.path+"?token=bad", a.secret, 400)
		dialSocket(t, srv, b.path, a.secret, 401)
		for _, change := range []object{
			{"externalId": "bulb-b"},
			{"protocolVersion": 2},
			{"capabilities": []object{{"key": "power.set", "version": 2, "purposes": []string{"DISPATCH"}}}},
			{"capabilities": []object{{"key": "server.exec", "version": 1, "purposes": []string{"DISPATCH"}}}},
			{"capabilities": []object{{"key": "power.set", "version": 1, "purposes": []string{"REPORT"}}}},
		} {
			invalid := dial(a)
			var o object
			_ = json.Unmarshal([]byte(encode(a.hello)), &o)
			for k, v := range change {
				o[k] = v
			}
			invalid.send(o)
			invalid.read("CLOSED")
		}
		open := func(v clientFixture) (peerSocket, object) {
			c := dial(v)
			c.send(v.hello)
			return c, c.read("WELCOME")
		}
		sensor, _ := open(s)
		sensor.send(object{"type": "HEARTBEAT"})
		sensor.read("PONG")
		f.count(t, "node_reports", 0)
		sample := climateMessage("n", now(), 22, 47)
		sample["type"] = "REPORT"
		sensor.send(sample)
		sensor.read("ACK")
		sensor.send(object{"type": "HEARTBEAT"})
		sensor.read("PONG")
		f.count(t, "node_report_latest where observed_at=?", 1, sample["observedAt"])
		old, g1 := open(a)
		active, g2 := open(a)
		if g1["generation"] == g2["generation"] {
			t.Fatal("stale generation")
		}
		old.read("CLOSED")
		other, _ := open(b)
		defer f.worker()()
		task := f.submitAction(powerAction(object{"nodeId": f.a}))
		op := f.op(task, f.a)
		if cmd := active.read("COMMAND"); cmd["operationId"] != op || cmd["externalId"] != "bulb-a" {
			t.Fatal(cmd)
		}
		// Inject a frame that was already queued by the displaced reader.
		// The endpoint, key, route, operation and capability are all valid.
		login, _, ok := f.q.socketLogin(a.endpoint, "Bearer "+a.secret)
		if !ok {
			t.Fatal("could not load current route credentials")
		}
		stale := device.Source{
			Protocol: "WSS", Endpoint: a.endpoint, External: login.External,
			Revision: login.Revision, CredentialVersion: login.CredentialVersion,
			Generation: field(g1, "generation"),
		}
		f.deliver(stale, frame(op, "superseded", "SUCCESS"), 403)
		f.count(t, "node_receipt_evidence where operation_id=?", 0, op)
		other.send(frame(op, "other", "SUCCESS"))
		if o := other.read("ERROR"); o["code"] != float64(403) {
			t.Fatal(o)
		}
		active.send(object{"type": "HEARTBEAT"})
		active.read("PONG")
		f.waitOperation(op, "DISPATCHING")
		active.send(frame(op, "accepted", "ACCEPTED"))
		active.read("ACK")
		f.waitOperation(op, "ACCEPTED")
		replacement, reconciled := open(a)
		if len(items(reconciled["pending"])) != 1 || at(items(reconciled["pending"])[0], "operationId") != op {
			t.Fatal(reconciled)
		}
		active.read("CLOSED")
		stale.Generation = field(g2, "generation")
		final := frame(op, "result", "SUCCESS")
		f.deliver(stale, final, 403)
		f.waitOperation(op, "ACCEPTED")
		progress := frame(op, "progress", "")
		delete(progress, "status")
		progress["type"] = "PROGRESS"
		progress["progress"] = 100
		replacement.send(progress)
		replacement.read("ACK")
		f.waitOperation(op, "ACCEPTED")
		replacement.send(final)
		replacement.read("ACK")
		f.waitDeviceStatus(task, "SUCCESS")
		sensor.send(object{"type": "REPORT", "data": strings.Repeat("a", 33<<10)})
		sensor.read("CLOSED")
		other.send(object{"type": "HEARTBEAT"})
		other.read("PONG")
		f.patch("credentials/"+a.key, object{"status": "DISABLED"})
		dialSocket(t, srv, a.path, a.secret, 401)
		replacement.send(frame(op, "late", "FAILED"))
		replacement.read("ERROR")
		replacement.send(object{"type": "HEARTBEAT"})
		replacement.read("CLOSED")
		f.count(t, "node_receipt_evidence", 1)
		f.count(t, "audit_logs where details_json like ?", 0, "%"+a.secret+"%")
		if strings.Contains(encode(f.api("GET", "node-wss", nil, 200)), a.secret) {
			t.Fatal("key in response")
		}
	})
}

func TestWSSNegotiation(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		a := f.socket(f.a, "one", "power.set", "DISPATCH", "RECEIPT")
		f.api("POST", "node-wss", object{"name": "shared", "credentialId": a.key, "config": object{"externalId": "other", "purposes": []string{"REPORT"}}}, 409)
		f.api("POST", "nodes/"+f.a+"/routes/preview", f.routeInput(f.a, "power.set", controlChannels(a.endpoint, "two")...), 409)
		srv := httptest.NewTLSServer(f.q.api.DeviceListener())
		defer srv.Close()
		defer f.q.api.StopDeviceSockets()
		c := dialSocket(t, srv, a.path, a.secret, 101)
		a.hello["capabilities"] = []object{{"key": "power.set", "version": 1, "purposes": []string{"RECEIPT"}}}
		c.send(a.hello)
		c.read("WELCOME")
		defer f.worker()()
		task := f.submitAction(powerAction(object{"nodeId": f.a}))
		f.waitDeviceStatus(task, "FAILED")
		f.count(t, "node_action_targets where sent_at is null", 1)
		c.send(object{"type": "HEARTBEAT"})
		c.read("PONG")
	})
}
