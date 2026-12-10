package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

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

func testMixedDockerSection(t *testing.T, a *API, call func(string, string, object, int) *httptest.ResponseRecorder, server string) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != prefix+"servers/"+server+"/runtime-services" || r.URL.Query().Get("type") != "SYSTEMD" {
			t.Error("mixed view requested the wrong upstream section")
		}
		if _, e := r.Cookie("veyops_session"); e != nil {
			t.Error("session missing")
		}
		fmt.Fprint(w, `{"data":{"items":[{"id":"example.service","type":"SYSTEMD"}],"errors":[]}}`)
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	previous := a.SharedGraph
	a.SharedGraph = &SharedPlanGraph{Origin: u}
	defer func() { a.SharedGraph = previous }()
	w := call("GET", "servers/"+server+"/runtime-services", nil, 200)
	var envelope struct {
		Data struct{ Items, Errors []object }
	}
	if e := json.Unmarshal(w.Body.Bytes(), &envelope); e != nil {
		t.Fatal(e)
	}
	d := envelope.Data
	if len(d.Items) != 1 || d.Items[0]["id"] != "example.service" || len(d.Errors) != 1 || d.Errors[0]["type"] != "DOCKER" {
		t.Fatal("offline Docker hid independent systemd results", d)
	}
}
