package control

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Optional legacy side of TestMigrationPilot. The caller supplies a trusted
// Jenkins WAR. Never attach to an existing instance or inherit its credentials.
func runJenkinsSamples(t *testing.T, war, base string, samples []migrationSample, verify func(string) int) {
	t.Helper()
	home := t.TempDir()
	target := filepath.Join(t.TempDir(), "catalog.json")
	// The two loopback listeners model separately revocable write grants.
	// The target remains frozen between owners, including during failback.
	var mu sync.Mutex
	owner, writes := "Jenkins", 0
	receiver := func(actor string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if owner != actor {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			switch r.Method {
			case "PUT":
				body, err := io.ReadAll(io.LimitReader(r.Body, 1024))
				if err != nil || string(body) != samples[1].content || os.WriteFile(target, body, 0600) != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				writes++
				w.WriteHeader(http.StatusCreated)
			case "GET":
				http.ServeFile(w, r, target)
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		}))
	}
	oldTarget, newTarget := receiver("Jenkins"), receiver("Veyops")
	defer oldTarget.Close()
	defer newTarget.Close()
	deny := func(url string) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), "PUT", url, strings.NewReader(samples[1].content))
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatal("inactive writer retained access")
		}
	}
	handoff := func(next string, expected int) {
		t.Helper()
		mu.Lock()
		if writes != expected {
			t.Errorf("%s writes=%d want %d", owner, writes, expected)
		}
		owner, writes = "", 0
		mu.Unlock()
		deny(oldTarget.URL)
		deny(newTarget.URL)
		mu.Lock()
		owner = next
		mu.Unlock()
	}
	deny(newTarget.URL)
	init := filepath.Join(home, "init.groovy.d")
	if err := os.Mkdir(init, 0700); err != nil {
		t.Fatal(err)
	}
	jobs, err := os.ReadFile(filepath.Join("testdata", "migration", "jobs.groovy"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(init, "jobs.groovy"), jobs, 0600); err != nil {
		t.Fatal(err)
	}
	war, err = filepath.Abs(war)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "java", "-Xmx512m", "-Djava.awt.headless=true", "-Duser.home="+home,
		"-Djenkins.install.runSetupWizard=false", "-Dhudson.model.UpdateCenter.never=true", "-Dhudson.model.DownloadService.never=true",
		"-jar", war, "--httpListenAddress=127.0.0.1", "--httpPort=0", "--webroot="+filepath.Join(home, "war"))
	cmd.Dir = home
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "JENKINS_HOME=" + home, "GIT_CONFIG_NOSYSTEM=1",
		"SAMPLE_BASE=" + base, "SITE_PIN=" + samples[0].commit, "CATALOG_PIN=" + samples[1].commit, "SAMPLE_TARGET=" + oldTarget.URL}
	logs, err := os.Create(filepath.Join(home, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = cmd.Wait() }()
	defer func() { cancel(); <-done }()
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	wait := func(stage string) map[string]json.RawMessage {
		for {
			select {
			case <-done:
				t.Fatalf("Jenkins ended before producing results: %v", cmd.ProcessState)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-poll.C:
				data, err := os.ReadFile(filepath.Join(home, stage+".json"))
				if os.IsNotExist(err) {
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				var results map[string]json.RawMessage
				if err := json.Unmarshal(data, &results); err != nil {
					t.Fatal(err)
				}
				if failure := results["error"]; failure != nil {
					t.Fatal("Jenkins sample failed:", string(failure))
				}
				return results
			}
		}
	}
	results := wait("results")
	for _, s := range samples {
		var result struct {
			Commit, Payload string
			MS              int64
		}
		if err := json.Unmarshal(results[s.name], &result); err != nil {
			t.Fatal(err)
		}
		if result.Commit != s.commit || result.Payload != s.content {
			t.Fatal("Jenkins commit or output mismatch for " + s.name)
		}
		t.Logf("Jenkins %s commit=%s sha256=%s total=%dms", s.name, s.commit, s.digest(), result.MS)
	}
	if delivered, err := os.ReadFile(target); err != nil || string(delivered) != samples[1].content {
		t.Fatal("Jenkins isolated deployment did not match the build")
	}
	handoff("Veyops", 1)
	deny(oldTarget.URL)
	expected := verify(newTarget.URL)
	if t.Failed() {
		return
	}
	handoff("Jenkins", expected)
	deny(newTarget.URL)
	if err := os.WriteFile(filepath.Join(home, "resume"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if string(wait("restored")["restored"]) != "true" {
		t.Fatal("old job did not resume")
	}
	handoff("", 1)
	t.Logf("single-writer rehearsal: Jenkins x1 -> paused -> Veyops x%d -> paused -> Jenkins x1; old history retained", expected)
}
