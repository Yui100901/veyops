package control

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// Mirror sshd's per-session agent socket. The actual git and ssh clients
// run with a clean environment and must bind the destination host key.
func fixtureAgentSocket(t *testing.T, c *ssh.ServerConn) (string, func()) {
	dir, err := os.MkdirTemp("", "veyops-agent-")
	if err != nil {
		t.Error(err)
		return "", nil
	}
	socket := filepath.Join(dir, "a")
	l, err := net.Listen("unix", socket)
	if err != nil {
		os.RemoveAll(dir)
		t.Error(err)
		return "", nil
	}
	go func() {
		for {
			unix, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer unix.Close()
				ch, reqs, err := c.OpenChannel("auth-agent@openssh.com", nil)
				if err != nil {
					return
				}
				defer ch.Close()
				go ssh.DiscardRequests(reqs)
				go func() { _, _ = io.Copy(ch, unix); _ = ch.CloseWrite() }()
				_, _ = io.Copy(unix, ch)
			}()
		}
	}()
	return socket, func() { l.Close(); os.RemoveAll(dir) }
}

func fixtureKey(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, raw, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(raw, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	return signer, string(pem.EncodeToMemory(block))
}

func fixtureGit(t *testing.T, dir string) func(...string) string {
	t.Helper()
	return func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.test", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.test")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git fixture %v %v %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
}

func fixtureGitSSH(t *testing.T, host, deploy ssh.Signer, repo string) string {
	t.Helper()
	cfg := ssh.ServerConfig{PublicKeyCallback: func(m ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if m.User() == "git" && bytes.Equal(k.Marshal(), deploy.PublicKey().Marshal()) {
			return nil, nil
		}
		return nil, errors.New("untrusted deploy key")
	}}
	cfg.AddHostKey(host)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer conn.Close()
				client, channels, requests, err := ssh.NewServerConn(conn, &cfg)
				if err != nil {
					return
				}
				defer client.Close()
				go ssh.DiscardRequests(requests)
				for ch := range channels {
					if ch.ChannelType() != "session" {
						ch.Reject(ssh.Prohibited, "denied")
						continue
					}
					session, reqs, err := ch.Accept()
					if err != nil {
						return
					}
					for req := range reqs {
						var payload struct{ Command string }
						if req.Type != "exec" || ssh.Unmarshal(req.Payload, &payload) != nil || payload.Command != "git-upload-pack '/team/App.git'" {
							req.Reply(false, nil)
							continue
						}
						req.Reply(true, nil)
						cmd := exec.CommandContext(t.Context(), "git", "upload-pack", repo)
						in, err := cmd.StdinPipe()
						if err != nil {
							session.Close()
							return
						}
						go func() { _, _ = io.Copy(in, session); _ = in.Close() }()
						cmd.Stdout, cmd.Stderr = session, session.Stderr()
						code := uint32(0)
						if cmd.Run() != nil {
							code = 1
						}
						session.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
						break
					}
					session.Close()
				}
			})
		}
	})
	t.Cleanup(func() { l.Close(); wg.Wait() })
	return "ssh://git@" + l.Addr().String() + "/team/App.git"
}
