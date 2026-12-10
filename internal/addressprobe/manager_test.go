package addressprobe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestPinnedTLSObservation(t *testing.T) {
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(302) }))
	defer endpoint.Close()
	roots := x509.NewCertPool()
	roots.AddCert(endpoint.Certificate())
	observed := "10.1.2.3"
	n := network{
		lookup: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(observed)}, nil
		},
		dial: func(ctx context.Context, netw, dst string) (net.Conn, error) {
			if dst != observed+":443" {
				t.Fatalf("unpinned destination %s", dst)
			}
			return (&net.Dialer{}).DialContext(ctx, netw, endpoint.Listener.Addr().String())
		},
		tlsConfig: &tls.Config{RootCAs: roots},
	}
	r := n.check(t.Context(), "https://example.com/orders")
	if r.Status != "UP" || r.HTTP == nil || *r.HTTP != 302 || r.Expiry == nil || r.Trace.Stage != nil {
		t.Fatal(r)
	}
	for _, s := range []string{"DNS", "TCP", "TLS", "HTTP"} {
		if _, ok := r.Trace.Durations[s]; !ok {
			t.Fatal(s, r)
		}
	}
	n.lookup = func(context.Context, string, string) ([]netip.Addr, error) { return nil, errors.New("no DNS record") }
	r = n.check(t.Context(), "https://example.com/orders")
	if r.Status != "DOWN" || *r.Trace.Stage != "DNS" || len(r.Trace.Durations) != 1 {
		t.Fatal(r)
	}
	n.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr(observed), netip.MustParseAddr("127.0.0.1")}, nil
	}
	n.dial = func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("denied address set reached dial")
		return nil, nil
	}
	if r = n.check(t.Context(), "http://orders.test"); r.Category != "POLICY" {
		t.Fatal(r)
	}
}
