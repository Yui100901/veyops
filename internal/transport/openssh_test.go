package transport

import (
	"bytes"
	"context"
	"fmt"
	"golang.org/x/crypto/ssh"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestOpenSSH(t *testing.T) {
	if os.Getenv("VEYOPS_TEST_SSHD") == "" {
		t.Skip("set VEYOPS_TEST_SSHD to the OpenSSH server executable")
	}
	tmp := t.TempDir()
	account, e := user.Current()
	if e != nil {
		t.Fatal(e)
	}
	key := func(name, kind string) []byte {
		p := filepath.Join(tmp, name)
		cmd := exec.Command("ssh-keygen", "-q", "-t", kind, "-N", "", "-f", p)
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		v, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	host := key("host", "ed25519")
	key("ecdsa", "ecdsa")
	private := key("id", "ed25519")
	signer, e := ssh.ParsePrivateKey(host)
	if e != nil {
		t.Fatal(e)
	}
	port, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	addr := port.Addr().(*net.TCPAddr)
	port.Close()
	cfg := fmt.Sprintf("ListenAddress 127.0.0.1\nPort %d\nHostKey %s/host\nAuthorizedKeysFile %s/id.pub\nPidFile %s/pid\nStrictModes no\nPasswordAuthentication no\nUsePAM no\nPermitRootLogin prohibit-password\nSubsystem sftp internal-sftp\n", addr.Port, tmp, tmp, tmp)
	cfg += "HostKey " + tmp + "/ecdsa\n"
	config := filepath.Join(tmp, "sshd_config")
	if e = os.WriteFile(config, []byte(cfg), 0600); e != nil {
		t.Fatal(e)
	}
	log, e := os.Create(filepath.Join(tmp, "sshd.log"))
	if e != nil {
		t.Fatal(e)
	}
	defer log.Close()
	daemon := exec.Command(os.Getenv("VEYOPS_TEST_SSHD"), "-D", "-e", "-f", config)
	daemon.Stderr = log
	if e = daemon.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { daemon.Process.Kill(); daemon.Wait() }()
	endpoint := Endpoint{Address: addr.String(), User: account.Username, Fingerprint: ssh.FingerprintSHA256(signer.PublicKey())}
	credential := map[string]string{"privateKey": string(private)}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var client *SSHClient
	for ctx.Err() == nil {
		client, _, e = Dial(ctx, endpoint, credential)
		if e == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if e != nil {
		b, _ := os.ReadFile(log.Name())
		t.Fatalf("sshd: %v: %s", e, b)
	}
	defer client.Close()
	wrong := endpoint
	wrong.Fingerprint = strings.Repeat("0", 64)
	if c, _, e := Dial(ctx, wrong, credential); e == nil {
		c.Close()
		t.Fatal("accepted different host key")
	}
	s, e := client.NewSession()
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Run("exit 7"); e == nil {
		t.Fatal("lost nonzero exit")
	}
	s.Close()
	base := filepath.Join(tmp, "workspace")
	if e = os.Mkdir(base, 0700); e != nil {
		t.Fatal(e)
	}
	e = WithFiles(ctx, client, base, func(f *Files) error {
		if e := f.WriteNew("file", strings.NewReader("中文"), 6); e != nil {
			return e
		}
		var b bytes.Buffer
		if e := f.Read("file", &b, 6); e != nil {
			return e
		}
		if b.String() != "中文" {
			t.Fatal(b.String())
		}
		if e := f.WriteNew("file", strings.NewReader("new"), 3); e == nil {
			t.Fatal("overwrote existing file")
		}
		if e := f.WriteNew("large", strings.NewReader("too much"), 3); e == nil {
			t.Fatal("exceeded budget")
		}
		if e := f.Read("../id", &b, 4096); e == nil {
			t.Fatal("accepted traversal")
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	entries, e := os.ReadDir(base)
	if e != nil || len(entries) != 1 {
		t.Fatal("partial upload retained", entries, e)
	}
	// Drop a busy connection while another authenticated client remains live.
	for range 3 {
		interrupted, stop := context.WithCancel(ctx)
		separate, _, err := Dial(interrupted, endpoint, credential)
		if err != nil {
			stop()
			t.Fatal(err)
		}
		active, err := separate.NewSession()
		if err != nil {
			stop()
			separate.Close()
			t.Fatal(err)
		}
		_, err = active.StdinPipe()
		if err == nil {
			err = active.Start("exec cat")
		}
		if err != nil {
			stop()
			separate.Close()
			t.Fatal(err)
		}
		ended := make(chan error, 1)
		go func() { ended <- active.Wait() }()
		stop()
		stop()
		select {
		case err = <-ended:
			if err == nil {
				t.Fatal("connection loss reported as success")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("SSH wait remained blocked")
		}
		active.Close()
		separate.Close()
		sibling, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		err = sibling.Run("true")
		sibling.Close()
		if err != nil {
			t.Fatal("sibling SSH session lost", err)
		}
	}
	// Replace this disposable daemon's authorized key while a sibling is live.
	newKey := key("rotated", "ed25519")
	pub, err := os.ReadFile(filepath.Join(tmp, "rotated.pub"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "id.pub"), pub, 0600); err != nil {
		t.Fatal(err)
	}
	if old, phase, err := Dial(ctx, endpoint, credential); err == nil || phase != "AUTHENTICATION" {
		if old != nil {
			old.Close()
		}
		t.Fatal("revoked key accepted or misclassified", phase, err)
	}
	expiring, stop := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer stop()
	rotated, _, err := Dial(expiring, endpoint, map[string]string{"privateKey": string(newKey)})
	if err != nil {
		t.Fatal(err)
	}
	defer rotated.Close()
	session, err := rotated.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if _, err = session.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err = session.Run("exec cat"); err == nil || expiring.Err() != context.DeadlineExceeded {
		t.Fatal("SSH timeout not observed", err, expiring.Err())
	}
}
func TestWorkspaceCommand(t *testing.T) {
	dir := t.TempDir()
	if e := os.Mkdir(filepath.Join(dir, "src"), 0700); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	cmd := Command(ctx, "pwd")
	if runtime.GOOS == "windows" {
		cmd = Command(ctx, "cmd.exe", "/d", "/c", "cd")
	}
	release, e := InWorkspace(cmd, dir, "src")
	if e != nil {
		t.Fatal(e)
	}
	defer release()
	if b, e := cmd.Output(); e != nil || strings.TrimSpace(string(b)) != filepath.Join(dir, "src") {
		t.Fatal(string(b), e)
	}
	if _, e = InWorkspace(cmd, dir, "../elsewhere"); e == nil {
		t.Fatal("allowed escape")
	}
	short, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	command := Command(short, "sh", "-c", "sleep 30 & wait")
	if runtime.GOOS == "windows" {
		command = Command(short, "ping.exe", "-n", "30", "127.0.0.1")
	}
	start := time.Now()
	if e := command.Run(); e == nil || time.Since(start) > 3*time.Second {
		t.Fatal("child group not stopped", e)
	}
}
