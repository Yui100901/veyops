package flowsteps

import (
	"strings"
	"testing"
)

func TestConfirmationScope(t *testing.T) {
	c := Object{"role": "OPERATOR", "independent": true, "userIds": []any{"owner", "second"}}
	for _, tc := range []struct {
		id, role string
		ok       bool
	}{{"owner", "ADMIN", false}, {"unlisted", "ADMIN", false}, {"second", "VIEWER", false}, {"second", "OPERATOR", true}, {"second", "ADMIN", true}} {
		if CanConfirm(c, "owner", tc.id, tc.role) != tc.ok {
			t.Fatal(tc)
		}
	}
	c["role"] = "ADMIN"
	if CanConfirm(c, "owner", "second", "OPERATOR") {
		t.Fatal("admin role required")
	}
}

func TestBoundedProbe(t *testing.T) {
	c := Object{"probe": Object{"type": "TEXT_VALUE"}, "items": []any{"温度", "就绪"}, "key": "value", "op": "EQ", "value": "就绪"}
	if _, err := Probe(c, nil); err != "" {
		t.Fatal(err)
	}
	for _, bad := range []any{strings.Repeat(" ", 501), "token=secret", Object{"raw": "x"}, false, nil} {
		c["items"] = []any{bad}
		if _, err := Probe(c, nil); err == "" {
			t.Fatal("unsafe input")
		}
	}
	delete(c, "items")
	c["probe"] = Object{"type": "CHECK"}
	if _, err := Probe(c, nil); err == "" {
		t.Fatal("must not run a command")
	}
}
