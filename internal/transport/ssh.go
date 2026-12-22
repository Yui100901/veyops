// Package transport provides context-bound connections and subprocesses. It
// accepts resolved identities from the domain layer and has no database access.
package transport

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/Yui100901/veyops/internal/gitssh"
	"github.com/Yui100901/veyops/internal/hostkey"
	"golang.org/x/crypto/ssh"
)

var ErrChangedHostKey = errors.New("SSH 主机指纹已变化")

type Endpoint struct{ Address, User, Fingerprint string }
type SSHClient struct {
	*ssh.Client
	stop func() bool
	Git  gitssh.Forwarder
}

func (c *SSHClient) Close() error { c.stop(); return c.Client.Close() }

func Dial(ctx context.Context, t Endpoint, cred map[string]string) (*SSHClient, string, error) {
	fail := func(phase, msg string) (*SSHClient, string, error) { return nil, phase, errors.New(msg) }
	if t.Fingerprint == "" {
		return fail("CONNECTION", "缺少已确认的主机指纹")
	}
	var method ssh.AuthMethod
	if key := cred["privateKey"]; key != "" {
		var signer ssh.Signer
		var e error
		if pass := cred["passphrase"]; pass != "" {
			signer, e = ssh.ParsePrivateKeyWithPassphrase([]byte(key), []byte(pass))
		} else {
			signer, e = ssh.ParsePrivateKey([]byte(key))
		}
		if e != nil {
			return fail("AUTHENTICATION", "SSH 密钥无效")
		}
		method = ssh.PublicKeys(signer)
	} else if pw := cred["password"]; pw != "" {
		method = ssh.Password(pw)
	} else {
		return fail("AUTHENTICATION", "缺少 SSH 凭据")
	}
	deadline := time.Now().Add(15 * time.Second)
	if until, ok := ctx.Deadline(); ok && until.Before(deadline) {
		deadline = until
	}
	d := net.Dialer{Deadline: deadline}
	var algorithms []string
	for {
		conn, e := d.DialContext(ctx, "tcp", t.Address)
		if e != nil {
			return fail("CONNECTION", "无法连接 SSH 主机")
		}
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		conn.SetDeadline(deadline)
		matched := false
		var rejected string
		cfg := ssh.ClientConfig{User: t.User, Auth: []ssh.AuthMethod{method}, HostKeyAlgorithms: algorithms, HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if !hostkey.Equal(t.Fingerprint, ssh.FingerprintSHA256(k)) {
				rejected = k.Type()
				return ErrChangedHostKey
			}
			matched = true
			return nil
		}}
		c, ch, req, e := ssh.NewClientConn(conn, t.Address, &cfg)
		if e == nil {
			conn.SetDeadline(time.Time{})
			return &SSHClient{Client: ssh.NewClient(c, ch, req), stop: stop}, "", nil
		}
		stop()
		conn.Close()
		if matched {
			return fail("AUTHENTICATION", "SSH 认证失败")
		}
		if rejected != "" {
			algorithms = hostkey.NextAlgorithms(algorithms, rejected)
			if len(algorithms) != 0 {
				continue
			}
		}
		if rejected != "" || algorithms != nil {
			return nil, "CONNECTION", ErrChangedHostKey
		}
		return fail("CONNECTION", "SSH 握手或主机指纹核对失败")
	}
}
