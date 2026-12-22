package gitssh

import (
	"crypto/ed25519"
	"crypto/rand"
	"golang.org/x/crypto/ssh"
	"testing"
	"time"
)

func TestAgentSession(t *testing.T) {
	signer := func() ssh.Signer {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		key, err := ssh.NewSignerFromKey(private)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	host, key := signer(), signer()
	l := &lease{identity: &Identity{key: key, host: host.PublicKey()}, until: time.Now().Add(time.Minute)}
	agent := &gitAgent{owner: &Forwarder{current: l}, lease: l}
	session := make([]byte, 32)
	if _, err := rand.Read(session); err != nil {
		t.Fatal(err)
	}
	bind := func(h ssh.Signer, forward bool) error {
		sig, err := h.Sign(rand.Reader, session)
		if err != nil {
			t.Fatal(err)
		}
		_, err = agent.Extension("session-bind@openssh.com", ssh.Marshal(struct {
			Host, Session, Signature []byte
			Forwarded                bool
		}{h.PublicKey().Marshal(), session, ssh.Marshal(sig), forward}))
		return err
	}
	auth := func(user string) []byte {
		return ssh.Marshal(struct {
			Session               []byte
			Type                  byte
			User, Service, Method string
			Signed                bool
			Algorithm             string
			Key                   []byte
		}{session, 50, user, "ssh-connection", "publickey", true, ssh.KeyAlgoED25519, key.PublicKey().Marshal()})
	}
	sign := func(data []byte) error { _, err := agent.Sign(key.PublicKey(), data); return err }
	if sign(auth("git")) == nil || bind(signer(), false) == nil || bind(host, true) == nil {
		t.Fatal("accepted missing, wrong or forwarded session")
	}
	if err := bind(host, false); err != nil {
		t.Fatal(err)
	}
	if bind(host, false) == nil || sign(auth("root")) == nil || sign([]byte("other")) == nil || sign(append(auth("git"), 0)) == nil {
		t.Fatal("accepted data outside the exact git login")
	}
	l.until = time.Now().Add(-time.Hour)
	if sign(auth("git")) == nil {
		t.Fatal("expired")
	}
	l.until = time.Now().Add(time.Minute)
	agent.owner.current = nil
	if sign(auth("git")) == nil {
		t.Fatal("detached")
	}
	agent.owner.current = l
	if err := sign(auth("git")); err != nil {
		t.Fatal(err)
	}
	if sign(auth("git")) == nil {
		t.Fatal("reused signer")
	}
}

func TestAddresses(t *testing.T) {
	for _, v := range []string{"git@example.test:team/app.git", "ssh://git@example.test:2222/team/repo", "ssh://git@example.test/prefix/team/r.git"} {
		if !Valid(v) {
			t.Error(v)
		}
	}
	for _, v := range []string{"https://a/b/c", "git@-oProxyCommand:team/r.git", "git@x:y", "ssh://git@host:0/org/r", "git@x:/org/y", "git@x:org/y/x'", "ssh://git@a/owner/../r.git", "ssh://git@a:100000/a/b", "ssh://git@x//x/y", "git@x:team/a\nb"} {
		if Valid(v) {
			t.Error(v)
		}
	}
}
