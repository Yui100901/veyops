package control

import (
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/workspace"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

func TestLiveArtifactImage(t *testing.T) {
	socket := os.Getenv("VEYOPS_TEST_ENGINE_SOCKET")
	if socket == "" {
		t.Skip("requires isolated Engine socket")
	}
	t.Setenv("DOCKER_HOST", "unix://"+socket)
	t.Setenv("DOCKER_CONTEXT", "default")
	c, err := dockerendpoint.Open(socket, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := t.Context()
	info, err := c.Info(ctx, client.InfoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ref := "busybox:1.36.1"
	img, err := c.ImageInspect(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	platform := img.Os + "/" + img.Architecture
	if img.Variant != "" {
		platform += "/" + img.Variant
	}
	q := &request{Request: httptest.NewRequestWithContext(ctx, "GET", "/", nil)}
	p := object{"builderId": "manager", "kind": "DOCKER_IMAGE", "location": "DOCKER_ENGINE", "platform": platform, "imageReference": ref, "imageId": img.ID, "engineId": info.Info.ID}
	check := func(byRef bool, want artifactCheck) {
		t.Helper()
		if got := q.probeArtifactImage(sshTarget{}, p, byRef, false); got != want {
			t.Fatalf("verify reference %t wanted %v got %v", byRef, want, got)
		}
	}
	check(true, artifactAvailable)
	p["imageId"] = "sha256:" + strings.Repeat("0", 64)
	check(true, artifactChanged)
	p["imageId"] = img.ID
	p["imageReference"] = "veyops-missing-" + uuid.NewString() + ":unused"
	check(true, artifactMissing)
	check(false, artifactAvailable)
	p["engineId"] = "changed"
	check(false, artifactChanged)
}

func TestArtifactVerificationRemote(t *testing.T) {
	bash := "bash"
	if runtime.GOOS == "windows" {
		bash = filepath.Join(os.Getenv("ProgramFiles"), "Git", "bin", "bash.exe")
		if _, err := os.Stat(bash); err != nil {
			t.Skip("no local bash for SSH fixture")
		}
	}
	home := t.TempDir()
	canonical := func(args ...string) string {
		t.Helper()
		b, err := exec.CommandContext(t.Context(), bash, append([]string{"-c", "cd -P -- \"$1\" && pwd -P", "test"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatal(err, string(b))
		}
		return strings.TrimSpace(string(b))
	}
	remote := canonical(filepath.ToSlash(home))
	v, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	tID, slot := uuid.NewString(), uuid.NewString()
	q := &request{api: &API{Vault: v}}
	ev := artifactEvidence{Host: sshTarget{ID: tID, Fingerprint: "fp"}, Physical: object{
		"kind": "DIRECTORY", "serverId": tID, "hostKeyFingerprint": "fp", "path": remote + "/.veyops/artifacts/" + slot + "/payload", "ownerToken": v.ArtifactOwner(tID, slot),
	}}
	run := func(expected int, digest string) {
		t.Helper()
		script, err := q.artifactScript(ev)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), bash, "-s")
		cmd.Stdin = strings.NewReader("HOME=" + shellArgument(remote) + "\n" + script)
		b, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != expected || string(b) != digest {
			t.Fatalf("expected %d %q, got %v: %s", expected, digest, err, b)
		}
	}
	write := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(home, ".veyops", "artifacts", slot)
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dir, ".owner"), v.ArtifactOwner(tID, slot))
	run(44, "")
	payload := filepath.Join(dir, "payload")
	if err = os.Mkdir(payload, 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(payload, "file '中文.txt"), "body")
	sum, err := workspace.Directory(t.Context(), payload, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	run(0, fmt.Sprintf("%s:%d", sum.SHA256, sum.SizeBytes))
	write(filepath.Join(dir, ".owner"), "wrong")
	run(45, "")
	ev.Physical["path"] = remote + "/.veyops/artifacts/../" + slot + "/payload"
	if _, err = q.artifactScript(ev); err == nil {
		t.Fatal("accepted invalid server slot")
	}
	if runtime.GOOS != "linux" {
		return
	}
	root := "~/test root"
	project, flow := "example", uuid.NewString()
	w := filepath.Join(home, "test root", project, flow)
	ctl := filepath.Join(filepath.Dir(w), ".runs", flow)
	for _, path := range []string{w, ctl} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	owner := v.RemoteWorkspaceOwner(flow, project, tID, root)
	write(filepath.Join(ctl, "owner"), owner)
	write(filepath.Join(ctl, "lock"), "")
	stat, err := exec.CommandContext(t.Context(), "stat", "-c", "%d:%i", w).Output()
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(ctl, "identity"), string(stat))
	write(filepath.Join(w, ".env"), "ignored")
	write(filepath.Join(w, "omit[1]"), "ignored")
	write(filepath.Join(w, "omit1"), "keep")
	ev.Physical["path"] = w
	ev.Physical["workspace"] = object{"targetRoot": root, "projectSlug": project, "runId": flow, "excludePaths": []any{"omit[1]"}}
	ev.Physical["ownerToken"] = owner
	sum, err = workspace.Directory(t.Context(), w, true, []string{"omit[1]"})
	if err != nil {
		t.Fatal(err)
	}
	run(0, fmt.Sprintf("%s:%d", sum.SHA256, sum.SizeBytes))
	write(filepath.Join(ctl, "identity"), "1:2")
	run(45, "")
}
