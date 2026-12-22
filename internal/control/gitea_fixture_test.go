package control

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A disposable Gitea, never an existing service. The synthetic account is
// only used to prepare repositories and send pushes in this test process.
type giteaFixture struct {
	base, password string
	env            []string
	db             *sql.DB
}

func newGiteaFixture(t *testing.T) *giteaFixture {
	t.Helper()
	binary := os.Getenv("VEYOPS_TEST_GITEA")
	if binary == "" {
		t.Skip("set VEYOPS_TEST_GITEA to the trusted local Gitea binary")
	}
	bin, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	port, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer port.Close()
	g := &giteaFixture{base: "http://" + port.Addr().String(), env: []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GITEA_WORK_DIR=" + home, "USER=" + u.Username,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
	}}
	config := filepath.Join(home, "app.ini")
	db := filepath.Join(home, "gitea.db")
	settings := fmt.Sprintf(`RUN_USER = %s
RUN_MODE = prod
[server]
DOMAIN = 127.0.0.1
HTTP_ADDR = 127.0.0.1
HTTP_PORT = %d
ROOT_URL = %s/
OFFLINE_MODE = true
DISABLE_SSH = true
LFS_START_SERVER = true
[database]
DB_TYPE = sqlite3
PATH = %s
[security]
INSTALL_LOCK = true
[service]
DISABLE_REGISTRATION = true
[webhook]
ALLOWED_HOST_LIST = 127.0.0.1
DELIVER_TIMEOUT = 30
[mailer]
ENABLED = false
[actions]
ENABLED = false
[log]
LEVEL = Warn
`, u.Username, port.Addr().(*net.TCPAddr).Port, g.base, db)
	if err = os.WriteFile(config, []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 4*time.Minute)
	t.Cleanup(cancel)
	cli := func(args ...string) *exec.Cmd {
		c := exec.CommandContext(ctx, bin, append([]string{"-w", home, "-c", config}, args...)...)
		c.Env, c.Dir = g.env, home
		return c
	}
	if err = cli("migrate").Run(); err != nil {
		t.Fatal("Gitea migration failed (requires a non-root test user)", err)
	}
	out, err := cli("admin", "user", "create", "--username", "pilot", "--email", "pilot@example.invalid", "--random-password", "--random-password-length", "32", "--must-change-password=false").Output()
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(out)) {
		if s, ok := strings.CutPrefix(line, "generated random password is '"); ok {
			g.password = strings.TrimSuffix(strings.TrimSpace(s), "'")
		}
	}
	if len(g.password) != 32 {
		t.Fatal("unexpected Gitea fixture CLI output")
	}
	port.Close()
	web := cli("web")
	if err = web.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = web.Wait() }()
	t.Cleanup(func() {
		_ = web.Process.Signal(os.Interrupt)
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			cancel()
			<-done
		}
	})
	deadline := time.After(25 * time.Second)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			t.Fatal("isolated Gitea failed to start")
		case <-deadline:
			t.Fatal("isolated Gitea startup timeout")
		case <-ticker.C:
			res, e := giteaFixtureClient.Get(g.base + "/api/v1/version")
			if e != nil {
				continue
			}
			res.Body.Close()
			if res.StatusCode != 200 {
				continue
			}
			g.db, err = sql.Open("sqlite", "file:"+db+"?mode=ro")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { g.db.Close() })
			return g
		}
	}
}

var giteaFixtureClient = &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (g *giteaFixture) post(t *testing.T, path string, body object) object {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "POST", g.base+"/api/v1"+path, strings.NewReader(encode(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("pilot", g.password)
	req.Header.Set("Content-Type", "application/json")
	res, err := giteaFixtureClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out object
	if res.StatusCode != 201 || json.NewDecoder(res.Body).Decode(&out) != nil {
		t.Fatalf("isolated Gitea %s returned %d", path, res.StatusCode)
	}
	return out
}

func (g *giteaFixture) git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(g.env, "GIT_AUTHOR_NAME=Pilot", "GIT_AUTHOR_EMAIL=pilot@example.invalid", "GIT_COMMITTER_NAME=Pilot", "GIT_COMMITTER_EMAIL=pilot@example.invalid",
		"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=http."+g.base+"/.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte("pilot:"+g.password)),
		"GIT_CONFIG_KEY_1=http.followRedirects", "GIT_CONFIG_VALUE_1=false")
	if err := cmd.Run(); err != nil {
		t.Fatalf("fixture git %s failed: %v", args[0], err)
	}
}
