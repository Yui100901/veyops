package control

import (
	"crypto/sha256"
	"fmt"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Verify the two-way protocol using an isolated HOME and a real shell behind loopback SSH.
func TestArtifactPruneSSH(t *testing.T) {
	bash := "bash"
	if runtime.GOOS == "windows" {
		bash = filepath.Join(os.Getenv("ProgramFiles"), "Git", "bin", "bash.exe")
		if _, err := os.Stat(bash); err != nil {
			t.Skip("local bash unavailable")
		}
	}
	controlDatabases(t, func(t *testing.T, driver, location string) {
		home := t.TempDir()
		raw, err := exec.CommandContext(t.Context(), bash, "-c", `cd -P -- "$1" && pwd -P`, "test", filepath.ToSlash(home)).Output()
		if err != nil {
			t.Fatal(err)
		}
		path := strings.TrimSpace(string(raw))
		f := newArtifactFixture(t, driver, location)
		server, fp := f.reclaimHost(t, func(ch ssh.Channel, cmd string) bool {
			if cmd != "bash -s" {
				return false
			}
			run := exec.CommandContext(t.Context(), bash, "-s")
			in, err := run.StdinPipe()
			if err != nil {
				t.Error(err)
				return false
			}
			run.Stdout = ch
			if err = run.Start(); err != nil {
				t.Error(err)
				return false
			}
			go func() {
				defer in.Close()
				io.WriteString(in, "HOME="+shellArgument(path)+"\n")
				io.Copy(in, ch)
			}()
			_ = run.Wait()
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{uint32(run.ProcessState.ExitCode())}))
			return true
		})
		hosts, err := f.q.sshTargets([]string{server})
		if err != nil {
			t.Fatal(err)
		}
		id := uuid.NewString()
		folder := filepath.Join(home, ".veyops", "artifacts", id)
		if err = os.MkdirAll(folder, 0700); err != nil {
			t.Fatal(err)
		}
		owner := f.q.api.Vault.ArtifactOwner(server, id)
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte("foo")))
		p := object{"serverId": server, "location": "SERVER_PATH", "hostKeyFingerprint": fp, "kind": "FILE", "owner": "MANAGED", "path": path + "/.veyops/artifacts/" + id + "/payload", "sizeBytes": float64(3), "sha256": digest, "ownerToken": owner}
		put := func(name, value string) {
			if err := os.WriteFile(filepath.Join(folder, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		put(".owner", owner)
		put(".digest", digest+":3")
		put("payload", "bar")
		check := func(want string, fence func() error) {
			t.Helper()
			got := f.q.removeRemoteSlot(artifactEvidence{Physical: p, Host: hosts[0]}, fence)
			if got.status != want {
				t.Fatal(got)
			}
		}
		ok := func() error { return nil }
		check("RETRY", func() error { t.Error("unverified digest accepted"); return nil })
		put("payload", "foo")
		check("RETRY", func() error { return errCleanupClaim })
		check("RETRY", func() error { put("payload", "bar"); return nil })
		if b, err := os.ReadFile(filepath.Join(folder, "payload")); err != nil || string(b) != "bar" {
			t.Fatal("replaced payload removed", err)
		}
		put("payload", "foo")
		check("DELETED", ok)
		if _, err := os.Stat(folder); !os.IsNotExist(err) {
			t.Fatal("slot still present", err)
		}
		check("DELETED", ok)
	})
}
