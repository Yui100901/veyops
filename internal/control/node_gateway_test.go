package control

import (
	"context"
	"crypto/x509"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testGatewaySecret = "gateway-fixture-key-unique"

func gatewayOp() object {
	return object{"id": "power.set", "version": 1, "operation": "relay.set", "parameters": object{"on": "enabled"}}
}

func (f *nodeFixture) registerGateway(name string) object {
	f.t.Helper()
	k := f.create("credentials", object{"type": "API_KEY", "name": "key-" + name, "secret": object{"apiKey": testGatewaySecret}})
	return f.create("node-gateways", object{"name": name, "origin": "https://example.com:8443", "address": "192.0.2.11", "credentialId": k["id"], "operations": []object{gatewayOp()}})
}

func (f *nodeFixture) identity(node, capability, purpose, action string) string {
	f.t.Helper()
	path := "nodes/" + node
	v := obj(f.api("POST", path+"/identities", object{"id": capability, "version": 1, "purpose": purpose, "action": action, "expectedRevision": f.get(path)["revision"]}, 200))
	token := field(v, "token")
	if (action == "DISABLE") != (token == "") {
		f.t.Fatal("unexpected token reveal")
	}
	return token
}
func (f *nodeFixture) link(node, gateway, external string) string {
	f.t.Helper()
	path := "nodes/" + node
	f.api("POST", path+"/gateway", object{"gatewayId": gateway, "externalId": external, "expectedRevision": f.get(path)["revision"]}, 200)
	return f.identity(node, "power.set", "RECEIPT", "ISSUE")
}

func (f *nodeFixture) verifyIdentity(key, purpose, node string) {
	f.t.Helper()
	q := *f.q
	q.Request = httptest.NewRequestWithContext(f.t.Context(), "POST", "/", nil)
	q.Header.Set("Authorization", "Bearer "+key)
	expected := node
	if expected == "" {
		_ = q.row("select node_id from node_identities where digest=?", tokenHash(key)).Scan(&expected)
		if expected == "" {
			expected = "missing"
		}
	}
	result, err := q.jobTransaction(func() (any, error) { return q.nodeGrant(purpose, expected) })
	if node == "" {
		if err == nil {
			f.t.Fatal("accepted invalid identity")
		}
	} else if err != nil || result.(nodeGrant).Node != node {
		f.t.Fatal("unexpected device grant", err)
	}
}

func TestNodeGatewayBindings(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		a, b, s := f.device("plug", "A"), f.device("plug", "B"), f.device("sensor", "温度")
		report := f.identity(s, "climate.report", "REPORT", "ISSUE")
		f.verifyIdentity(report, "REPORT", s)
		f.verifyIdentity(report, "RECEIPT", "")
		f.api("POST", "nodes/"+a+"/identities", object{"id": "power.set", "version": 1, "purpose": "REPORT", "action": "ISSUE", "expectedRevision": 1}, 400)
		f.api("POST", "nodes/"+a+"/identities", object{"id": "power.set", "version": 1, "purpose": "RECEIPT", "action": "ISSUE", "expectedRevision": 1}, 409)
		f.api("POST", "credentials", object{"name": "bad", "type": "API_KEY", "secret": object{"apiKey": report}}, 400)
		f.api("GET", "nodes/"+f.server+"/access", nil, 404)
		g := f.registerGateway("机房")
		id := field(g, "id")
		path := "node-gateways/" + id
		for _, bad := range []object{
			{"id": "climate.report", "version": 1, "operation": "forbidden", "parameters": object{}},
			{"id": "power.set", "version": 1, "operation": "cat /etc", "parameters": object{"on": "enabled"}},
			{"id": "power.set", "version": 1, "operation": "relay", "parameters": object{"on": "url"}},
			{"id": "power.set", "version": 1, "operation": "relay", "parameters": object{"extra": "enabled"}},
			{"id": "power.set", "version": 1, "operation": "relay", "parameters": object{"on": "enabled"}, "url": "http://bad"},
		} {
			f.api("PATCH", path, object{"operations": []object{bad}, "expectedRevision": 1}, 400)
		}
		cred := "credentials/" + field(g, "credentialId")
		if v := f.get(cred + "/usage"); v["total"] != float64(1) || !strings.Contains(encode(v), "受管网关") {
			t.Fatal("gateway usage missing")
		}
		f.api("DELETE", cred, nil, 409)
		receipt := f.link(a, id, "socket-01")
		f.api("POST", "nodes/"+b+"/gateway", object{"gatewayId": id, "externalId": "socket-01", "expectedRevision": 1}, 409)
		f.link(b, id, "socket-02")
		f.verifyIdentity(receipt, "RECEIPT", a)
		cross := *f.q
		cross.Request = httptest.NewRequestWithContext(t.Context(), "POST", "/", nil)
		cross.Header.Set("Authorization", "Bearer "+receipt)
		if _, err := cross.jobTransaction(func() (any, error) { return cross.nodeGrant("RECEIPT", b) }); err == nil {
			t.Fatal("cross-device token accepted")
		}
		f.verifyIdentity(receipt, "REPORT", "")
		f.verifyIdentity(testGatewaySecret, "RECEIPT", "")
		if w := f.call(t, "GET", "nodes", nil, map[string]string{"Authorization": "Bearer " + report}); w.Code != 401 {
			t.Fatal(w.Code)
		}
		group := f.group("电源", a, b)
		if group["canControl"] != true {
			t.Fatal(group)
		}
		for _, key := range []string{report, receipt, testGatewaySecret} {
			data := encode([]any{f.api("GET", "node-gateways", nil, 200), f.get("nodes/" + s + "/access"), f.get("nodes/" + a + "/access"), f.get("nodes/" + a), f.get(cred + "/usage")})
			if strings.Contains(data, key) || strings.Contains(data, tokenHash(key)) {
				t.Fatal("leaked identity in read API")
			}
			f.count(t, "audit_logs where details_json like ?", 0, "%"+key+"%")
		}
		f.patch(cred, object{"secret": object{"apiKey": "new-outbound-key"}})
		if at(items(f.api("GET", "node-gateways", nil, 200))[0], "revision") != float64(2) {
			t.Fatal("gateway revision did not change")
		}
		f.api("POST", path+"/test", object{"expectedRevision": 1}, 409)
		replacement := f.identity(a, "power.set", "RECEIPT", "ROTATE")
		f.verifyIdentity(receipt, "RECEIPT", "")
		f.verifyIdentity(replacement, "RECEIPT", a)
		second := f.registerGateway("新网关")
		current := f.link(a, field(second, "id"), "socket-01")
		f.verifyIdentity(replacement, "RECEIPT", "")
		f.verifyIdentity(current, "RECEIPT", a)
		f.patch("node-gateways/"+field(second, "id"), object{"status": "DISABLED", "expectedRevision": 1})
		f.verifyIdentity(current, "RECEIPT", "")
		if f.get("node-groups/" + field(group, "id"))["canControl"] != false {
			t.Fatal("inactive gateway remains ready")
		}
		f.identity(s, "climate.report", "REPORT", "DISABLE")
		f.verifyIdentity(report, "REPORT", "")
		f.count(t, "node_identities where node_id=? and digest is null", 1, s)
		for _, role := range []string{"OPERATOR", "VIEWER"} {
			f.put(t, "update users set role=? where id='u'", role)
			for _, route := range []string{"node-gateways", "nodes/" + a + "/access"} {
				f.api("GET", route, nil, 403)
			}
			for _, route := range []string{"node-gateways", path + "/test", "nodes/" + a + "/gateway", "nodes/" + s + "/identities"} {
				f.api("POST", route, object{}, 403)
			}
			f.api("PATCH", path, object{}, 403)
		}
	})
}

func (f *nodeFixture) gatewayPeer(handler http.HandlerFunc) *httptest.Server {
	f.t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	f.t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	f.q.api.gateway = gatewayClient{roots: pool, dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" || addr != "192.0.2.11:8443" {
			f.t.Error("not pinned", addr)
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}
	return srv
}

func TestNodeGatewayTransport(t *testing.T) {
	for _, origin := range []string{"http://example.com", "https://user@host", "https://example.com/health", "https://example.com?test", "https://example.com#", "https://example.com:0", "https://192.0.2.12", "https://localhost", "https://example.com:65536"} {
		if _, _, e := gatewayEndpoint(origin, "192.0.2.11"); e == nil {
			t.Fatal("invalid origin accepted", origin)
		}
	}
	for _, ip := range []string{"host", "::1", "127.0.0.1", "169.254.169.254", "0.0.0.0", "::ffff:127.0.0.1", "ff02::1", "fd00:ec2::254", "fd00:ec2:0:0:0:0:0:0254", "100.100.100.200"} {
		if _, _, e := gatewayEndpoint("https://example.com", ip); e == nil {
			t.Fatal("invalid IP accepted", ip)
		}
	}
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		g := f.registerGateway("tls")
		path := "node-gateways/" + field(g, "id") + "/test"
		var calls atomic.Int32
		f.gatewayPeer(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/health" || r.Header.Get("Authorization") != "Bearer "+testGatewaySecret || r.Host != "example.com:8443" {
				t.Error("unexpected probe")
				w.WriteHeader(400)
				return
			}
			switch calls.Add(1) {
			case 1:
				w.WriteHeader(204)
			case 2:
				http.Redirect(w, r, "https://example.com/actions", 307)
			case 3:
				_, _ = io.WriteString(w, strings.Repeat("z", gatewayPacketLimit+1))
			case 4:
				time.Sleep(100 * time.Millisecond)
			case 5:
				http.Error(w, testGatewaySecret, 500)
			}
		})
		req := object{"expectedRevision": 1}
		f.api("POST", path, req, 200)
		for range 2 {
			f.api("POST", path, req, 502)
		}
		f.q.api.gateway.timeout = 40 * time.Millisecond
		f.api("POST", path, req, 502)
		f.q.api.gateway.timeout = time.Second
		if strings.Contains(encode(f.api("POST", path, req, 502)), testGatewaySecret) {
			t.Fatal("echoed secret")
		}
		f.q.api.gateway.roots = x509.NewCertPool()
		f.api("POST", path, req, 502)
		if calls.Load() != 5 {
			t.Fatal("unexpected network traffic", calls.Load())
		}
		f.put(t, "update node_ingress_limits set hits=10,window_start=?", now()/60000)
		f.api("POST", path, req, 429)
		if _, e := f.q.api.gateway.exchange(t.Context(), gatewayConnection{"https://example.com", "192.0.2.11", ""}, make([]byte, gatewayPacketLimit+1)); e == nil {
			t.Fatal("oversized payload")
		}
	})
}
