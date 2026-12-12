package dockerinventory

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"github.com/Yui100901/veyops/internal/transport"
	"golang.org/x/crypto/ssh"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"
)

// The SSH peer accepts only direct-streamlocal. CI forwards to the live daemon,
// while development tests forward the same channel to a protocol fixture.
func TestSocketForwardOnly(t *testing.T) {
	socket := os.Getenv("VEYOPS_TEST_ENGINE_SOCKET")
	network, addr := "unix", socket
	if socket == "" {
		socket = "/run/user/2000/docker.sock"
		engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("API-Version", "1.48")
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/_ping" {
				fmt.Fprint(w, "OK")
			} else if r.URL.Path == "/v1.48/images/json" {
				fmt.Fprint(w, "[]")
			} else if r.Method == "GET" && r.URL.Path == "/v1.48/containers/json" && r.URL.Query().Get("all") == "1" {
				fmt.Fprint(w, `[{"Id":"fixture","Names":["/backup"],"State":"exited","Command":"private","Mounts":[{"Type":"bind","Source":"/private","Destination":"/input","RW":false},{"Type":"volume","Name":"data","Destination":"/data","RW":true}]},{"Id":"unnamed","Names":[],"State":"created","Mounts":[]}]`)
			} else {
				http.NotFound(w, r)
			}
		}))
		defer engine.Close()
		network, addr = "tcp", engine.Listener.Addr().String()
	}
	_, key, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	signer, e := ssh.NewSignerFromKey(key)
	if e != nil {
		t.Fatal(e)
	}
	server := ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if string(p) != "fixture" {
			return nil, fmt.Errorf("authentication failed")
		}
		return nil, nil
	}}
	server.AddHostKey(signer)
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	done := make(chan error, 1)
	go func() {
		raw, e := l.Accept()
		if e != nil {
			done <- e
			return
		}
		defer raw.Close()
		conn, chans, reqs, e := ssh.NewServerConn(raw, &server)
		if e != nil {
			done <- e
			return
		}
		defer conn.Close()
		go ssh.DiscardRequests(reqs)
		for ch := range chans {
			var p struct {
				Path, Reserved string
				Flags          uint32
			}
			if ch.ChannelType() != "direct-streamlocal@openssh.com" || ssh.Unmarshal(ch.ExtraData(), &p) != nil || p.Path != socket {
				ch.Reject(ssh.Prohibited, "socket only")
				continue
			}
			target, e := net.Dial(network, addr)
			if e != nil {
				ch.Reject(ssh.ConnectionFailed, "unavailable")
				continue
			}
			c, requests, e := ch.Accept()
			if e != nil {
				target.Close()
				continue
			}
			go ssh.DiscardRequests(requests)
			go func() { defer target.Close(); io.Copy(target, c) }()
			go func() { defer c.Close(); io.Copy(c, target) }()
		}
		done <- nil
	}()
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	cl, _, e := transport.Dial(ctx, transport.Endpoint{Address: l.Addr().String(), User: "fixture", Fingerprint: ssh.FingerprintSHA256(signer.PublicKey())}, map[string]string{"password": "fixture"})
	if e != nil {
		t.Fatal(e)
	}
	r, e := Open(socket, cl.DialContext)
	if e != nil {
		cl.Close()
		t.Fatal(e)
	}
	_, e = r.Images(ctx)
	if e == nil {
		var containers []map[string]any
		containers, e = r.TransferContainers(ctx)
		if e == nil && network == "tcp" {
			want := []map[string]any{
				{"id": "fixture", "name": "backup", "state": "exited", "mounts": []map[string]any{
					{"type": "bind", "destination": "/input", "writable": false},
					{"type": "volume", "name": "data", "destination": "/data", "writable": true},
				}},
				{"id": "unnamed", "name": "unnamed", "state": "created", "mounts": []map[string]any{}},
			}
			if !reflect.DeepEqual(containers, want) {
				t.Errorf("unexpected backup candidates: %#v", containers)
			}
		}
	}
	r.Close()
	cl.Close()
	if e != nil {
		t.Fatal(e)
	}
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal("SSH session was not released")
	}
}
