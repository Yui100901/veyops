package taskworker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func shellFixture(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		sh := filepath.Join(os.Getenv("ProgramFiles"), "Git", "bin", "bash.exe")
		if _, err := os.Stat(sh); err != nil {
			t.Skip("install Git Bash to run the local shell fixture")
		}
		return sh
	}
	return "/bin/sh"
}
func TestCanvasWorkspaceWorker(t *testing.T) {
	sh := shellFixture(t)
	databases(t, func(t *testing.T, q, _ *Queue) {
		root := t.TempDir()
		id, p := seedJob(t, q, 2)
		linux, qa := "debian", "qa"
		p.Steps = nil
		p.CanvasWorkspace = &CanvasWorkspace{Root: "~/test ' workspace", Slug: "demo", Retention: "KEEP_ON_FAILURE", Variables: map[string]string{"INPUT": "abc' $(exit 98)\n$HOME"}}
		p.OperationChain = &Chain{
			Nodes: []Node{
				{ID: "entry", Type: "START"},
				{ID: "os", Type: "CONDITION", Fact: "OS"},
				{ID: "a", Type: "COMMAND", Step: Step{Name: "debian", Command: "mkdir sub && printf '%s' \"$INPUT\" > sub/debian"}},
				{ID: "b", Type: "COMMAND", Step: Step{Name: "other", Command: "mkdir sub && printf '%s' \"$INPUT\" > sub/other"}},
				{ID: "join", Type: "JOIN"},
				{ID: "parameter", Type: "CONDITION", Value: &qa},
				{ID: "check", Type: "COMMAND", Step: Step{Name: "verify", Directory: "sub", Command: "test \"$PWD\" = \"$VEYOPS_WORKSPACE/sub\" && test \"$(cat *)\" = \"$INPUT\" && printf '%s' *"}},
				{ID: "no", Type: "COMMAND", Step: Step{Name: "wrong", Command: "exit 97"}},
				{ID: "end", Type: "END"},
			},
			Edges: []Edge{{From: "entry", To: "os"}, {From: "os", To: "b"}, {From: "os", When: &linux, To: "a"}, {From: "a", To: "join"}, {From: "b", To: "join"}, {From: "join", To: "parameter"}, {From: "parameter", When: &qa, To: "check"}, {From: "parameter", To: "no"}, {From: "no", To: "end"}, {From: "check", To: "end"}},
		}
		body, _ := json.Marshal(p)
		statement(t, q, "update tasks set task_type='OPERATION_PLAN',payload_json=$1 where id=$2", string(body), id)
		var mu sync.Mutex
		seen := map[string]string{}
		host := NewHost(q, func(ctx context.Context, target Target, command string, emit func([]byte) error, check func(context.Context) error) Result {
			if err := check(ctx); err != nil {
				return uncertain(err.Error())
			}
			if command == factsProbe {
				distro := "debian"
				if target.Name == "1" {
					distro = "fedora"
				}
				if err := emit([]byte("os=" + distro + "\nprobeComplete=1\n")); err != nil {
					return uncertain(err.Error())
				}
				return success()
			}
			cmd := exec.CommandContext(ctx, sh, "-c", "export HOME=\"$PWD\"\n"+command)
			cmd.Dir = root
			data, err := cmd.CombinedOutput()
			if err != nil {
				t.Errorf("%s: %s %v", target.Name, data, err)
				return failed("DISPATCHED", "script failed")
			}
			if len(data) > 0 {
				mu.Lock()
				seen[target.Name] += string(data)
				mu.Unlock()
				if err = emit(data); err != nil {
					return uncertain(err.Error())
				}
			}
			return success()
		}, t.TempDir(), 1)
		if err := q.own(t.Context()); err != nil {
			t.Fatal(err)
		}
		j, err := q.claim(t.Context())
		if err != nil || j == nil {
			t.Fatal(j, err)
		}
		host.runJob(t.Context(), j)
		if status(t, q, id) != "SUCCESS" || seen["0"] != "debian" || seen["1"] != "other" {
			t.Fatal(status(t, q, id), seen)
		}
		files, err := os.ReadDir(filepath.Join(root, "test ' workspace", "demo"))
		if err != nil || len(files) != 0 {
			t.Fatal("unexpected retained directory", files, err)
		}
	})
}

func TestCanvasWorkspaceIsolation(t *testing.T) {
	sh := shellFixture(t)
	id := uuid.NewString()
	for _, policy := range []string{"ALWAYS_KEEP", "ALWAYS_CLEAN", "KEEP_ON_FAILURE"} {
		t.Run(policy, func(t *testing.T) {
			root := t.TempDir()
			w := CanvasWorkspace{Root: "~/base", Slug: "ops", Retention: policy}
			step := Step{Command: "exit 7"}
			s, err := w.session(id, []Step{step})
			if err != nil {
				t.Fatal(err)
			}
			run := func(script string) int {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), sh, "-c", "export HOME=\"$PWD\"\n"+script)
				cmd.Dir = root
				if err := cmd.Run(); err != nil {
					var e *exec.ExitError
					if !errors.As(err, &e) {
						t.Fatal(err)
					}
					return e.ExitCode()
				}
				return 0
			}
			if code := run(s.script(step, true, true, true)); code != 7 {
				t.Fatal(code)
			}
			dir := filepath.Join(root, "base", "ops", id)
			if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) != (policy == "ALWAYS_CLEAN") {
				t.Fatal(policy, err)
			}
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			foreign, err := w.session(id, nil)
			if err != nil {
				t.Fatal(err)
			}
			if run(foreign.script(Step{Command: "exit 0"}, true, true, true)) != 125 || run(foreign.script(Step{Command: "exit 0"}, false, true, true)) != 125 {
				t.Fatal("adopted an existing target")
			}
			if _, err := os.Stat(dir); err != nil {
				t.Fatal(err)
			}
			for _, bad := range []Step{{Directory: "../sibling"}, {Directory: "/tmp"}, {Command: strings.Repeat("'", 40000)}} {
				if _, err := w.session(id, []Step{bad}); err == nil {
					t.Fatal("invalid workspace accepted")
				}
			}
		})
	}
}
