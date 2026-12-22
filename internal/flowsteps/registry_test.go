package flowsteps

import (
	"math"
	"strings"
	"testing"
)

func TestContract(t *testing.T) {
	node := Object{"type": "FUNCTION", "operation": "BUILD"}
	step, reason := Resolve(node, nil)
	if reason != "" || step.Version != 1 || step.Program == nil || step.Validate == nil || step.Provider != "delivery" {
		t.Fatal(step, reason)
	}
	step.Modules[0] = "other"
	if _, m := Resolve(node, func(module string) bool { return module != "delivery" }); !strings.Contains(m, "delivery") {
		t.Fatal("descriptor mutation escaped")
	}
	for _, v := range []any{2, 1.2, "1", nil, -1} {
		node["stepVersion"] = v
		if _, m := Resolve(node, nil); m == "" {
			t.Fatal("unsupported version", v)
		}
	}
	for _, s := range Catalog(nil) {
		if s.Type == "" || s.Recovery == "" || s.Effect == "" || len(s.Modules) == 0 || len(s.Permissions) == 0 {
			t.Fatal(s)
		}
	}
	values := []Field{{Key: "v", Type: "NUMBER", Required: true}}
	for _, v := range []Object{{}, {"v": false}, {"v": math.NaN()}, {"v": "1"}, {"v": 0.0, "unexpected": true}} {
		if Check(values, v, true) == "" {
			t.Fatal("invalid payload", v)
		}
	}
	if Check(values, Object{"v": 0.0}, true) != "" || Check(values, nil, false) != "" {
		t.Fatal("empty draft or valid zero rejected")
	}
}
