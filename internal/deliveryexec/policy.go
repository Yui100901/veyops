package deliveryexec

import (
	"bytes"
	"encoding/json"
	"slices"
)

// Stored policies already passed the project configuration DTO. Preserve the
// configured health checks; an absent policy uses the same release defaults.
type Policy struct {
	RequireApproval    bool            `json:"requireApproval"`
	RequireCodeReview  bool            `json:"requireCodeReview"`
	ArchivePushedImage bool            `json:"archivePushedImage"`
	RollbackMode       string          `json:"rollbackMode"`
	PinnedDeploymentID string          `json:"pinnedDeploymentId,omitempty"`
	HealthCheck        json.RawMessage `json:"healthCheck"`
}

func EffectivePolicy(p Policy) Policy {
	if p.RollbackMode == "" {
		p.RollbackMode = "OFF"
	}
	if len(p.HealthCheck) == 0 || bytes.Equal(p.HealthCheck, []byte("null")) {
		p.HealthCheck = json.RawMessage(`{"attempts":1,"intervalSeconds":0,"timeoutSeconds":120}`)
	}
	return p
}

type ReleaseEndpoint struct {
	ID, Host, Username, CredentialID, CredentialNonce, HostKeyFingerprint, DockerSocketPath string
	Port                                                                                    int
}

type TargetCheck struct {
	Members         []string
	ExpectedMembers []string
	Targets         []ReleaseEndpoint
	Active          []ReleaseEndpoint
}

// Active is materialized from enabled servers and active credentials within
// the same transaction that will queue the task. No credential value is read.
func CheckTargets(check TargetCheck) string {
	if len(check.Members) == 0 || check.ExpectedMembers != nil && !slices.Equal(check.Members, check.ExpectedMembers) {
		return "MEMBERS"
	}
	active := make(map[string]ReleaseEndpoint, len(check.Active))
	for _, ep := range check.Active {
		active[ep.ID] = ep
	}
	for _, pin := range check.Targets {
		ep, ok := active[pin.ID]
		if !ok || !slices.Contains(check.Members, pin.ID) || !ep.matches(pin) {
			return "ENDPOINT"
		}
	}
	return "OK"
}

func (ep ReleaseEndpoint) matches(pin ReleaseEndpoint) bool {
	return ep.Host == pin.Host && ep.Port == pin.Port && ep.Username == pin.Username &&
		ep.CredentialID == pin.CredentialID && ep.HostKeyFingerprint != "" && ep.HostKeyFingerprint == pin.HostKeyFingerprint &&
		(pin.CredentialNonce == "" || ep.CredentialNonce == pin.CredentialNonce) &&
		(pin.DockerSocketPath == "" || ep.DockerSocketPath == pin.DockerSocketPath)
}
