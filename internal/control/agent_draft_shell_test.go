package control

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentDraftShell(t *testing.T) {
	const bad = "case \"$kind\" in\n dev) test -f f || { echo private-marker >&2; exit 1 } ;;\nesac"
	marker := filepath.Join(t.TempDir(), "not-run")
	for _, command := range []string{
		strings.Replace(bad, "exit 1 }", "exit 1; }", 1),
		"cat <<'DOC'\n" + bad + "\nDOC",
		"# if unbalanced; then\nprintf '%s' 'echo ) }'",
		"bash -c 'set -euo pipefail; echo \"$0\"'",
		"echo $(touch '" + marker + "')",
	} {
		if err := checkDraftShell("buildCommand", command); err != nil {
			t.Errorf("valid script rejected: %v", err)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("command substitution must never run")
	}
	if err := checkDraftCommand(object{"dockerfilePath": "dir/a(b/Dockerfile"}, "dockerfilePath", ""); err != nil {
		t.Fatal("a path is not a command", err)
	}
	check := func(err error, location string) {
		t.Helper()
		var hint draftInputHint
		if !errors.As(err, &hint) || !strings.Contains(hint.Error(), location) ||
			!strings.Contains(hint.Error(), "第 2 行") || strings.Contains(hint.Error(), "private-marker") {
			t.Errorf("expected a safe correction for %s, got %v", location, err)
		}
	}
	check(checkDraftCommand(object{"deployCommand": bad}, "deployCommand", ""), "deployCommand")
	step := object{"kind": "CHECK", "name": "check", "command": bad}
	good := object{"name": "ok", "kind": "BUILD", "command": "make"}
	for path, args := range map[string]object{
		"steps[1].command": {"steps": []object{good, step}},
		"parallel[1].steps[0].command": {"parallel": []object{
			{"name": "A", "steps": []object{good}}, {"name": "B", "steps": []object{step}},
		}},
		"condition.fallback.command": {"condition": object{
			"parameterKey": "ENV", "defaultValue": "dev",
			"cases":    []object{{"name": "dev", "value": "dev", "command": "make"}},
			"fallback": object{"name": "other", "command": bad},
		}},
	} {
		raw, _ := parseObject(encode(args))
		check((&draftBuilds{}).stages(&agentFlow{}, raw, object{}), path)
	}
	child := object{"name": "deploy", "artifactSlugs": []string{"dist"}, "deployCommand": bad}
	args, _ := parseObject(encode(object{"downstream": []object{child}}))
	_, err := draftBindings(args, nil, nil, nil)
	check(err, "downstream[0].deployCommand")
}
