package graphadvance

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/Yui100901/veyops/internal/taskworker"
)

func TestCommandsOnlyParallelizeAfterInitializationInDisjointDirectories(t *testing.T) {
	first := &nodeRun{key: "first", kind: "BUILD", status: "RUNNING", task: sql.NullString{Valid: true, String: "first"}}
	next := &nodeRun{key: "next", kind: "BUILD", status: "PENDING"}
	programs := map[string][]taskworker.Step{"first": {{Directory: "ui"}}, "next": {{Directory: "api"}}}
	run := &execution{route: &route{commands: &commandSet{Steps: programs}}, nodes: map[string]*nodeRun{"first": first, "next": next}}
	if run.commandReady(next) {
		t.Fatal("concurrent first use of workspace")
	}
	run.nodes["prepare"] = &nodeRun{key: "prepare", kind: "SHELL", status: "SUCCESS", task: sql.NullString{Valid: true, String: "prepare"}}
	for _, tt := range []struct {
		dir  string
		want bool
	}{{"api", true}, {"ui", false}, {"ui/lib", false}, {"ui-docs", true}, {"", false}, {"../api", false}} {
		programs["next"][0].Directory = tt.dir
		if run.commandReady(next) != tt.want {
			t.Errorf("unexpected admission for %q", tt.dir)
		}
	}
	programs["next"][0].Directory = "api"
	next.kind = "SHELL"
	if run.commandReady(next) {
		t.Fatal("shell ran beside a build")
	}
}

func TestCommandsRejectUnreviewedPrograms(t *testing.T) {
	shell := object{"command": "echo ok"}
	n := object{"id": "write", "type": "SHELL", "shell": shell}
	flow := object{"id": "s", "model": "FLOW_V2", "nodes": []any{
		object{"id": "s", "type": "START"}, n, object{"type": "END", "id": "e"},
	}, "edges": []any{object{"from": "s", "to": "write"}, object{"from": "write", "to": "e"}}}
	target := object{"id": "server", "host": "host", "username": "deploy", "port": 22, "credentialId": "key", "credentialNonce": "initial", "hostKeyFingerprint": "pin"}
	snapshot := object{"simplified": object{"placement": object{"location": "TARGET", "root": "~/runs", "projectSlug": "demo", "target": target}, "finish": object{"workspaceRetention": "ALWAYS_KEEP"}}}
	reject := func() {
		t.Helper()
		if _, _, err := Select(flow, snapshot); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("unbound or changed program accepted: %v", err)
		}
	}
	reject()
	if err := BindCommands(flow, snapshot); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Select(flow, snapshot); err != nil {
		t.Fatal(err)
	}
	shell["command"] = "echo changed"
	reject()
	shell["command"] = "echo ok"
	target["credentialNonce"] = "rotated"
	reject()
	target["credentialNonce"] = "initial"
	for _, field := range []string{"inputs", "outputs"} {
		n[field] = []any{object{"key": "value"}}
		if !errors.Is(BindCommands(flow, snapshot), ErrUnsupported) {
			t.Fatal("unsupported binding admitted", field)
		}
		delete(n, field)
	}
	shell["directory"] = "../outside"
	if !errors.Is(BindCommands(flow, snapshot), ErrUnsupported) {
		t.Fatal("unsafe directory admitted")
	}
}
