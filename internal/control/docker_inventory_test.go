package control

import "testing"

func TestDockerEndpointRotation(t *testing.T) {
	base := sshTarget{ID: "host-a", Host: "example", Port: 22, Username: "ops", Fingerprint: "old", CredentialID: "cred", Nonce: "rev1", Socket: "/run/docker.sock"}
	for _, change := range []func(*sshTarget){func(t *sshTarget) { t.ID = "host-b" }, func(t *sshTarget) { t.Host = "other" }, func(t *sshTarget) { t.Port = 2222 }, func(t *sshTarget) { t.Username = "other" }, func(t *sshTarget) { t.Fingerprint = "new" }, func(t *sshTarget) { t.Nonce = "rev2" }, func(t *sshTarget) { t.CredentialID = "new" }, func(t *sshTarget) { t.Socket = "/run/user/1000/docker.sock" }} {
		updated := base
		change(&updated)
		if dockerEndpoint(base) == dockerEndpoint(updated) {
			t.Fatal("endpoint identity collision after rotation")
		}
	}
}
