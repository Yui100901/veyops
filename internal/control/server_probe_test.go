package control

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"golang.org/x/crypto/ssh"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func authenticatedProbe(t *testing.T, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	const pw = "probe-password-fixture"
	cfg := &ssh.ServerConfig{PasswordCallback: func(meta ssh.ConnMetadata, value []byte) (*ssh.Permissions, error) {
		if meta.User() == "ops" && string(value) == pw {
			return nil, nil
		}
		return nil, errors.New("denied")
	}}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var clients sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, e := listener.Accept()
			if e != nil {
				return
			}
			clients.Go(func() {
				defer conn.Close()
				c, chans, reqs, e := ssh.NewServerConn(conn, cfg)
				if e != nil {
					return
				}
				defer c.Close()
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					if ch.ChannelType() != "session" {
						ch.Reject(ssh.UnknownChannelType, "session required")
						continue
					}
					session, reqs, e := ch.Accept()
					if e != nil {
						return
					}
					for req := range reqs {
						var payload struct{ Command string }
						if req.Type != "exec" || ssh.Unmarshal(req.Payload, &payload) != nil || payload.Command != serverProbe {
							req.Reply(false, nil)
							continue
						}
						req.Reply(true, nil)
						fmt.Fprintf(session, "Linux\nVEYOPS_OS=\"Linux Fixture\"\nVEYOPS_LOAD=1 2 3\nVEYOPS_MEM=100 42\nVEYOPS_DISK=200 10\n%s", pw)
						session.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
						session.Close()
						break
					}
				}
			})
		}
	}()
	defer func() { listener.Close(); <-done; clients.Wait() }()
	cred := data(call("POST", "credentials", object{"name": "ssh-check", "type": "SSH_PASSWORD", "secret": object{"password": pw}}, 201))
	cid := field(cred, "id")
	host := object{"host": "127.0.0.1", "port": listener.Addr().(*net.TCPAddr).Port}
	offer := data(call("POST", "servers/host-key/probe", host, 201))
	server := data(call("POST", "servers", object{"name": "local-probe", "host": host["host"], "port": host["port"], "username": "ops", "credentialId": cid, "hostKeyAcceptanceToken": offer["acceptanceToken"]}, 201))
	id := field(server, "id")
	result := call("POST", "servers/"+id+"/test", nil, 201)
	if strings.Contains(result.Body.String(), pw) {
		t.Fatal("secret returned from probe")
	}
	s := data(result)["server"].(object)
	if s["status"] != "ONLINE" || s["osType"] != "Linux Fixture" {
		t.Fatal("missing server observation", s)
	}
	route := "credentials/" + cid + "/usage/check"
	input := object{"kind": "server", "target": id}
	if data(call("POST", route, input, 201))["status"] != "VERIFIED" {
		t.Fatal("SSH did not verify")
	}
	call("PATCH", "credentials/"+cid, object{"secret": object{"password": "wrong-password"}}, 200)
	if data(call("POST", route, input, 201))["status"] != "FAILED" {
		t.Fatal("rotated credential was used as prior identity")
	}
}
