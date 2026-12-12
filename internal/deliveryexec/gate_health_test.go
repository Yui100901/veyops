package deliveryexec

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestGateAndScope(t *testing.T) {
	// Same bytes signed by graphGateHash for the recorded release.
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(`["run","approval","config",{"artifactIds":["art"],"kind":"RELEASE","serviceId":"svc"}]`)))
	scope := map[string]any{"kind": "RELEASE", "serviceId": "svc", "artifactIds": []string{"art"}}
	p := GateRequest{NodeType: "APPROVAL", RunID: "run", NodeID: "approval", ConfigurationHash: "config", ActorID: "admin", Decision: "APPROVE", ExpiresAt: 42, Now: 41, Expected: &hash, Waiting: map[string]any{"scope": scope, "scopeHash": hash}}
	got, e := DecideGate(p)
	if e != nil || got.Status != "SUCCESS" || got.Output["actorId"] != "admin" {
		t.Fatal(got, e)
	}
	scope["serviceId"] = "different"
	if _, err := DecideGate(p); err == nil {
		t.Fatal("changed scope accepted")
	}
	p.Now = 42
	if v, e := DecideGate(p); e != nil || !v.Expired {
		t.Fatal("expired gate accepted")
	}
	use := GateUse{Approval: &Scope{Kind: "RELEASE", ServiceID: "svc", ReleaseNodeID: "node", ServerIDs: []string{"a"}, ArtifactIDs: []string{"art"}}, NodeID: "node", ServiceID: "svc", ServerIDs: []string{"a"}, ArtifactIDs: []string{"art"}}
	if e := CheckScope(use); e != nil {
		t.Fatal(e)
	}
	use.ServerIDs = []string{"b"}
	if CheckScope(use) == nil {
		t.Fatal("changed target accepted")
	}
}
func TestProbeOutcomes(t *testing.T) {
	for _, tc := range []struct {
		input      string
		wantChecks int
		success    bool
	}{{"{\"outcome\":\"unhealthy\"}\n{\"outcome\":\"pass\"}", 2, true}, {"{\"outcome\":\"unknown\"}", 1, false}} {
		var b bytes.Buffer
		e := Health(t.Context(), HealthPlan{Attempts: 2, Count: 1}, json.NewDecoder(strings.NewReader(tc.input)), &b)
		if e != nil || strings.Contains(b.String(), `"outcome":"pass"`) != tc.success || strings.Count(b.String(), "\"check\"") != tc.wantChecks {
			t.Fatal(e, b.String())
		}
	}
	for n, expected := range map[int]string{0: "HEALTHY", 10: "UNHEALTHY", 1: "UNKNOWN", 127: "UNKNOWN"} {
		if Observe(Probe{ExitCode: &n}).Health != expected {
			t.Fatal(n)
		}
	}
}
