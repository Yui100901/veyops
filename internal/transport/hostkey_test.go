package transport

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/hostkey"
	"golang.org/x/crypto/ssh"
)

func TestMultipleHostKeys(t *testing.T) {
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var auth atomic.Int32
	cfg := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		auth.Add(1)
		if string(password) != "valid" {
			return nil, errors.New("bad password")
		}
		return nil, nil
	}}
	pins := map[string]string{}
	for _, key := range []any{ed, ec, rk} {
		signer, err := ssh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		cfg.AddHostKey(signer)
		pins[signer.PublicKey().Type()] = ssh.FingerprintSHA256(signer.PublicKey())
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				c.SetDeadline(time.Now().Add(5 * time.Second))
				conn, _, _, err := ssh.NewServerConn(c, cfg)
				if err == nil {
					defer conn.Close()
					conn.Wait()
				}
			}()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	addr := ln.Addr().String()
	wrong := strings.Repeat("0", 64)
	first, kind, err := hostkey.Observe(ctx, addr, "")
	if err != nil || first == "" || first != pins[kind] {
		t.Fatal("initial probe", kind, err)
	}
	if fp, alg, err := hostkey.Observe(ctx, addr, wrong); err != nil || alg != kind || first != fp {
		t.Fatal("unexpected replacement key", fp, alg, err)
	}
	endpoint := Endpoint{Address: addr, User: "test", Fingerprint: wrong}
	cred := map[string]string{"password": "valid"}
	if c, _, err := Dial(ctx, endpoint, cred); !errors.Is(err, ErrChangedHostKey) || c != nil || auth.Load() != 0 {
		t.Fatalf("changed key: client=%v, err=%v, authentications=%d", c != nil, err, auth.Load())
	}
	for alg, pin := range pins {
		endpoint.Fingerprint = pin
		auth.Store(0)
		if fp, kind, err := hostkey.Observe(ctx, addr, pin); err != nil || fp != pin || alg != kind || auth.Load() != 0 {
			t.Fatal("probe", alg, kind, err, auth.Load())
		}
		c, phase, err := Dial(ctx, endpoint, cred)
		if err != nil {
			t.Fatalf("%s: %s %v", alg, phase, err)
		}
		c.Close()
		if auth.Load() != 1 {
			t.Fatal("expected one authentication for", alg, auth.Load())
		}
		auth.Store(0)
		if _, phase, err := Dial(ctx, endpoint, map[string]string{"password": "invalid"}); err == nil || phase != "AUTHENTICATION" || auth.Load() != 1 {
			t.Fatalf("%s: phase=%s, err=%v, authentications=%d", alg, phase, err, auth.Load())
		}
	}
}
