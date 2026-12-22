// Package gitssh provides a read-only deploy identity scoped to one repository.
// Host login credentials and the process's ambient SSH agent are never used.
package gitssh

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-git/go-git/v6/plumbing/transport"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

const Kind = "GIT_SSH_KEY"

var (
	errBinding = errors.New("请核对 Git SSH 地址、专用 Ed25519 部署密钥、主机公钥和执行机范围")
	errRemote  = errors.New("Git SSH 连接失败，请核对网络、部署密钥与固定主机公钥")
	segment    = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)
)

type location struct {
	address, path string
}

// Preserve the absolute vs relative path distinction between URI and scp syntax.
func parse(raw string) (location, bool) {
	var host, path string
	port := "22"
	if rest, ok := strings.CutPrefix(raw, "git@"); ok {
		host, path, _ = strings.Cut(rest, ":")
		if strings.HasPrefix(path, "/") {
			return location{}, false
		}
	} else {
		u, err := url.Parse(raw)
		if err != nil || !strings.HasPrefix(raw, "ssh://git@") || u.User.String() != "git" ||
			strings.ContainsAny(raw, "%?#") || strings.HasSuffix(u.Host, ":") {
			return location{}, false
		}
		host, path = u.Hostname(), u.Path
		if p := u.Port(); p != "" {
			n, err := strconv.Atoi(p)
			if err != nil || n < 1 || n > 65535 || p != strconv.Itoa(n) {
				return location{}, false
			}
			port = p
		}
	}
	if !segment.MatchString(host) || strings.HasSuffix(host, ".") || strings.Contains(host, "..") || len(raw) > 2048 {
		return location{}, false
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) < 2 {
		return location{}, false
	}
	for _, s := range parts {
		if !segment.MatchString(s) || strings.Contains(s, "..") {
			return location{}, false
		}
	}
	return location{net.JoinHostPort(host, port), path}, true
}

func Valid(raw string) bool { _, ok := parse(raw); return ok }

type Identity struct {
	repository, hook string
	location         location
	servers          map[string]bool
	key              ssh.Signer
	host             ssh.PublicKey
}

func New(m map[string]string) (*Identity, error) {
	for k := range m {
		switch k {
		case "sshUrl", "hookUrl", "hostKey", "privateKey", "passphrase", "serverIds":
		default:
			return nil, errBinding
		}
	}
	raw := m["sshUrl"]
	loc, ok := parse(raw)
	if !ok {
		return nil, errBinding
	}
	if alias := m["hookUrl"]; alias != "" {
		u, e := url.Parse(alias)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/") || strings.ContainsAny(alias, "%?#\\ \t\r\n") ||
			!strings.HasSuffix(strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), ".git"), "/"+strings.TrimPrefix(strings.TrimSuffix(loc.path, ".git"), "/")) {
			return nil, errors.New("请明确登记同仓库的 HTTPS 克隆地址")
		}
	}
	servers := map[string]bool{}
	for _, s := range strings.Split(m["serverIds"], ",") {
		id, err := uuid.Parse(s)
		if err != nil || id.String() != s || servers[s] || len(servers) >= 100 {
			return nil, errBinding
		}
		servers[s] = true
	}
	pub, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(m["hostKey"])))
	if err != nil || len(options) > 0 || len(rest) > 0 || strings.ContainsAny(strings.TrimSpace(m["hostKey"]), "\r\n") ||
		pub.Type() != ssh.KeyAlgoED25519 {
		return nil, errBinding
	}
	var signer ssh.Signer
	if m["passphrase"] != "" {
		signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(m["privateKey"]), []byte(m["passphrase"]))
	} else {
		signer, err = ssh.ParsePrivateKey([]byte(m["privateKey"]))
	}
	if err != nil || signer.PublicKey().Type() != ssh.KeyAlgoED25519 || bytes.Equal(signer.PublicKey().Marshal(), pub.Marshal()) {
		return nil, errBinding
	}
	return &Identity{raw, m["hookUrl"], loc, servers, signer, pub}, nil
}

func (i *Identity) Matches(repository string) bool { return i != nil && i.repository == repository }
func (i *Identity) Allows(server string) bool      { return i != nil && i.servers[server] }
func (i *Identity) Alias() string                  { return i.hook }
func (i *Identity) HostKey() string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(i.host)))
}
func (i *Identity) Servers() []string { return slices.Sorted(maps.Keys(i.servers)) }

func (i *Identity) config() *ssh.ClientConfig {
	return &ssh.ClientConfig{User: "git", Auth: []ssh.AuthMethod{ssh.PublicKeys(i.key)},
		HostKeyCallback: ssh.FixedHostKey(i.host), HostKeyAlgorithms: []string{i.host.Type()}, Timeout: 10 * time.Second}
}

// Attach the pinned signer only to a matching upload-pack request. Override
// client-side ~/.ssh/config host/port aliases by dialing the registered endpoint.
func (i *Identity) ClientConfig(_ context.Context, req *transport.Request) (*ssh.ClientConfig, error) {
	if req == nil || req.URL == nil || req.URL.Scheme != "ssh" ||
		strings.TrimPrefix(req.URL.Path, "/") != strings.TrimPrefix(i.location.path, "/") || req.Command != "git-upload-pack" {
		return nil, errBinding
	}
	return i.config(), nil
}

func (i *Identity) Dial(ctx context.Context, _, _ string) (net.Conn, error) {
	d := net.Dialer{Timeout: 10 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", i.location.address)
	if err != nil {
		return nil, errRemote
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	return conn, nil
}

// Advertisement reads only protocol v0 refs. A flush ends the conversation.
func (i *Identity) Advertisement(ctx context.Context) ([]byte, error) {
	conn, err := i.Dial(ctx, "tcp", "")
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	c, ch, requests, err := ssh.NewClientConn(conn, i.location.address, i.config())
	if err != nil {
		return nil, errRemote
	}
	client := ssh.NewClient(c, ch, requests)
	defer client.Close()
	s, err := client.NewSession()
	if err != nil {
		return nil, errRemote
	}
	defer s.Close()
	s.Stdin = strings.NewReader("0000")
	out, err := s.StdoutPipe()
	if err != nil || s.Start("git-upload-pack '"+i.location.path+"'") != nil {
		return nil, errRemote
	}
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(out, limit+1))
	if err != nil || len(data) > limit || s.Wait() != nil {
		return nil, errRemote
	}
	return append([]byte("001e# service=git-upload-pack\n0000"), data...), nil
}
