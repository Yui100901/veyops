package deliveryexec

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestReleasePolicyDefaultsAndConfiguredProbes(t *testing.T) {
	defaults := EffectivePolicy(Policy{HealthCheck: json.RawMessage("null")})
	if defaults.RollbackMode != "OFF" || string(defaults.HealthCheck) != `{"attempts":1,"intervalSeconds":0,"timeoutSeconds":120}` || defaults.RequireApproval || defaults.RequireCodeReview {
		t.Fatalf("unexpected default policy: %+v", defaults)
	}
	p := Policy{RequireApproval: true, RequireCodeReview: true, ArchivePushedImage: true, RollbackMode: "PINNED", PinnedDeploymentID: "prior", HealthCheck: json.RawMessage(`{"attempts":3,"timeoutSeconds":15}`)}
	if got := EffectivePolicy(p); !reflect.DeepEqual(got, p) {
		t.Fatalf("saved policy changed: %+v", got)
	}
}

func TestReleaseEndpointFencedByActiveMemberAndPins(t *testing.T) {
	host := ReleaseEndpoint{ID: "first", Host: "server", Port: 22, Username: "ops", CredentialID: "key", CredentialNonce: "v2", HostKeyFingerprint: "sha256", DockerSocketPath: "/run/user/42/docker.sock"}
	for _, tc := range []struct {
		name   string
		mutate func(*TargetCheck)
		want   string
	}{
		{"current", func(*TargetCheck) {}, "OK"},
		{"order", func(c *TargetCheck) { c.Members = []string{"second", "first"} }, "MEMBERS"},
		{"disabled", func(c *TargetCheck) { c.Active = nil }, "ENDPOINT"},
		{"nonmember", func(c *TargetCheck) { c.ExpectedMembers = nil; c.Members = []string{"second"} }, "ENDPOINT"},
		{"credential rotated", func(c *TargetCheck) { c.Active[0].CredentialNonce = "v3" }, "ENDPOINT"},
		{"host key replaced", func(c *TargetCheck) { c.Active[0].HostKeyFingerprint = "changed" }, "ENDPOINT"},
		{"socket changed", func(c *TargetCheck) { c.Active[0].DockerSocketPath = "/run/docker.sock" }, "ENDPOINT"},
		{"missing host key", func(c *TargetCheck) { c.Active[0].HostKeyFingerprint = ""; c.Targets[0].HostKeyFingerprint = "" }, "ENDPOINT"},
		{"historic optional fields", func(c *TargetCheck) { c.Targets[0].DockerSocketPath = ""; c.Targets[0].CredentialNonce = "" }, "OK"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := TargetCheck{Members: []string{"first", "second"}, ExpectedMembers: []string{"first", "second"}, Active: []ReleaseEndpoint{host}, Targets: []ReleaseEndpoint{host}}
			tc.mutate(&c)
			if got := CheckTargets(c); got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}
