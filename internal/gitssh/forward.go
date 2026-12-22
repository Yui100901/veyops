package gitssh

import (
	"bytes"
	"crypto/rand"
	"errors"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// Forwarder is local to one authenticated execution host connection. Give
// each channel a separate OpenSSH session binding and a single-use signer.
// Never forward SSH_AUTH_SOCK from the worker or the server login key.
type Forwarder struct {
	mu        sync.Mutex
	installed bool
	current   *lease
}
type lease struct {
	identity *Identity
	until    time.Time
}

var errAgent = errors.New("Git SSH 需要执行机允许专用代理转发，并使用支持会话绑定的 OpenSSH 客户端")

func (f *Forwarder) Attach(client *ssh.Client, session *ssh.Session, id *Identity) (func(), error) {
	f.mu.Lock()
	if id == nil || f.current != nil {
		f.mu.Unlock()
		return nil, errAgent
	}
	if !f.installed {
		channels := client.HandleChannelOpen("auth-agent@openssh.com")
		if channels == nil {
			f.mu.Unlock()
			return nil, errAgent
		}
		f.installed = true
		go func() {
			for ch := range channels {
				f.mu.Lock()
				l := f.current
				f.mu.Unlock()
				if l == nil {
					_ = ch.Reject(ssh.Prohibited, "unavailable")
					continue
				}
				go f.serve(ch, l)
			}
		}()
	}
	f.current = &lease{id, time.Now().Add(5 * time.Minute)}
	f.mu.Unlock()
	release := func() { f.mu.Lock(); f.current = nil; f.mu.Unlock() }
	if agent.RequestAgentForwarding(session) != nil {
		release()
		return nil, errAgent
	}
	return release, nil
}

func (f *Forwarder) serve(ch ssh.NewChannel, l *lease) {
	c, reqs, err := ch.Accept()
	if err != nil {
		return
	}
	defer c.Close()
	go ssh.DiscardRequests(reqs)
	_ = agent.ServeAgent(&gitAgent{owner: f, lease: l}, c)
}

type gitAgent struct {
	owner   *Forwarder
	lease   *lease
	session []byte
	used    bool
}

func (a *gitAgent) active() bool {
	return a.owner.current == a.lease && time.Now().Before(a.lease.until) && !a.used
}

func (a *gitAgent) Extension(kind string, data []byte) ([]byte, error) {
	if kind != "session-bind@openssh.com" {
		return nil, agent.ErrExtensionUnsupported
	}
	var b struct {
		Host, Session, Signature []byte
		Forwarded                bool
	}
	var sig ssh.Signature
	a.owner.mu.Lock()
	defer a.owner.mu.Unlock()
	host := a.lease.identity.host
	if !a.active() || len(a.session) > 0 || ssh.Unmarshal(data, &b) != nil || b.Forwarded || len(b.Session) < 16 || len(b.Session) > 64 ||
		!bytes.Equal(b.Host, host.Marshal()) || ssh.Unmarshal(b.Signature, &sig) != nil || sig.Format != host.Type() || host.Verify(b.Session, &sig) != nil {
		return nil, errAgent
	}
	a.session = bytes.Clone(b.Session)
	return []byte{6}, nil // SSH_AGENT_SUCCESS
}

func (a *gitAgent) List() ([]*agent.Key, error) {
	a.owner.mu.Lock()
	defer a.owner.mu.Unlock()
	if !a.active() || len(a.session) == 0 {
		return nil, nil
	}
	pub := a.lease.identity.key.PublicKey()
	return []*agent.Key{{Format: pub.Type(), Blob: pub.Marshal()}}, nil
}

func (a *gitAgent) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	if flags != 0 {
		return nil, errAgent
	}
	return a.Sign(key, data)
}

func (a *gitAgent) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	a.owner.mu.Lock()
	defer a.owner.mu.Unlock()
	var auth struct {
		Session               []byte
		Type                  byte
		User, Service, Method string
		Signed                bool
		Algorithm             string
		Key                   []byte
		Rest                  []byte `ssh:"rest"`
	}
	id := a.lease.identity
	if !a.active() || len(a.session) == 0 || ssh.Unmarshal(data, &auth) != nil || !bytes.Equal(auth.Session, a.session) ||
		auth.Type != 50 || auth.User != "git" || auth.Service != "ssh-connection" || !auth.Signed ||
		auth.Algorithm != ssh.KeyAlgoED25519 || !bytes.Equal(auth.Key, id.key.PublicKey().Marshal()) || !bytes.Equal(auth.Key, key.Marshal()) {
		return nil, errAgent
	}
	switch auth.Method {
	case "publickey":
		if len(auth.Rest) != 0 {
			return nil, errAgent
		}
	case "publickey-hostbound-v00@openssh.com":
		var host struct{ Key []byte }
		if ssh.Unmarshal(auth.Rest, &host) != nil || !bytes.Equal(host.Key, id.host.Marshal()) {
			return nil, errAgent
		}
	default:
		return nil, errAgent
	}
	a.used = true
	return id.key.Sign(rand.Reader, data)
}
func (*gitAgent) Add(agent.AddedKey) error       { return errAgent }
func (*gitAgent) Remove(ssh.PublicKey) error     { return errAgent }
func (*gitAgent) RemoveAll() error               { return errAgent }
func (*gitAgent) Lock([]byte) error              { return errAgent }
func (*gitAgent) Unlock([]byte) error            { return errAgent }
func (*gitAgent) Signers() ([]ssh.Signer, error) { return nil, errAgent }
