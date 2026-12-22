package device

import "testing"

func TestRegistry(t *testing.T) {
	r := Registry{}
	p := []string{"REPORT"}
	if err := r.Register("example", Adapter{Module: "sensor", Purposes: p}); err != nil {
		t.Fatal(err)
	}
	p[0] = "DISPATCH"
	if !r["example"].Allows("REPORT") || r["example"].Allows("DISPATCH") {
		t.Fatal("mutable extension contract")
	}
	for name, ps := range map[string][]string{"example": {"REPORT"}, "invalid": {"EXEC"}, "bad": {"REPORT", "REPORT"}} {
		if r.Register(name, Adapter{Module: "sensor", Purposes: ps}) == nil {
			t.Fatal(name)
		}
	}
}
