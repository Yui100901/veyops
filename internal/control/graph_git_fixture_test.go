package control

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// The SSH fixture executes the production scripts. Use a random password
// and a private working directory for each test.
func graphCheckoutHost(t *testing.T, dir, password string) (int, string) {
	t.Helper()
	if len(password) < 32 {
		t.Fatal("use a fresh random SSH password")
	}
	config := ssh.ServerConfig{PasswordCallback: func(meta ssh.ConnMetadata, key []byte) (*ssh.Permissions, error) {
		if meta.User() == "deploy" && string(key) == password {
			return nil, nil
		}
		return nil, errors.New("wrong credential")
	}}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer conn.Close()
				client, channels, requests, err := ssh.NewServerConn(conn, &config)
				if err != nil {
					return
				}
				defer client.Close()
				go ssh.DiscardRequests(requests)
				for ch := range channels {
					if ch.ChannelType() != "session" {
						ch.Reject(ssh.UnknownChannelType, "session required")
						continue
					}
					channel, requests, err := ch.Accept()
					if err != nil {
						return
					}
					var socket string
					var release func()
					for req := range requests {
						if req.Type == "auth-agent-req@openssh.com" && socket == "" {
							socket, release = fixtureAgentSocket(t, client)
							req.Reply(socket != "", nil)
							continue
						}
						var p struct{ Command string }
						if req.Type != "exec" || ssh.Unmarshal(req.Payload, &p) != nil {
							req.Reply(false, nil)
							continue
						}
						if strings.Contains(p.Command, "fixture-git-") || strings.Contains(p.Command, password) {
							t.Error("credentials in SSH command")
						}
						req.Reply(true, nil)
						command := exec.CommandContext(t.Context(), "/bin/sh", "-c", p.Command)
						command.Dir = dir
						command.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
						if socket != "" {
							command.Env = append(command.Env, "SSH_AUTH_SOCK="+socket)
						}
						command.Stdin, command.Stdout, command.Stderr = channel, channel, channel.Stderr()
						code := uint32(0)
						if err := command.Run(); err != nil {
							code = 1
							if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() > 0 {
								code = uint32(exit.ExitCode())
							}
						}
						channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
						break
					}
					if release != nil {
						release()
					}
					channel.Close()
				}
			})
		}
	})
	t.Cleanup(func() { listener.Close(); wg.Wait() })
	return listener.Addr().(*net.TCPAddr).Port, ssh.FingerprintSHA256(signer.PublicKey())
}

func graphGitRemote(t *testing.T) (string, string, func() string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil || runtime.GOOS != "linux" {
		t.Skip("Linux Git HTTP fixture required")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=git@example.test", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=git@example.test")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git fixture: %v %s", err, b)
		}
		return strings.TrimSpace(string(b))
	}
	run("init", "-b", "main", "repo")
	run("-C", "repo", "commit", "--allow-empty", "-m", "base")
	if err := os.WriteFile(filepath.Join(dir, "repo", "version"), []byte("first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "repo", ".env"), []byte("LATE=from-file\nFINAL=from-file\nSECRET=fixture-git-env-private\nVEYOPS_PROJECT_SLUG=override\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("-C", "repo", "add", "version", ".env")
	run("-C", "repo", "commit", "-m", "first")
	run("-C", "repo", "tag", "-a", "v1", "-m", "tag")
	for _, repo := range []string{"App.git", "Tools.git"} {
		run("clone", "--bare", "repo", repo)
		run("--git-dir="+repo, "config", "uploadpack.allowReachableSHA1InWant", "true")
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/team")
		user, pass, _ := r.BasicAuth()
		want := "fixture-git-first"
		if strings.HasPrefix(r.URL.Path, "/Tools.git/") {
			want = "fixture-git-second"
		}
		if user != "git" || pass != want {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(401)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL, run("-C", "repo", "rev-parse", "HEAD"), func() string {
		t.Helper()
		run("-C", "repo", "commit", "--allow-empty", "-m", "new")
		run("-C", "repo", "push", "../App.git", "main")
		return run("-C", "repo", "rev-parse", "HEAD")
	}
}
