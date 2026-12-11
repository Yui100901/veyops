package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/dockerinventory"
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

func registeredImageRow(imageID, engineID, tag string) object {
	return object{
		"id": "artifact", "storage_type": "REMOTE_IMAGE", "storage_key": tag,
		"server_id": "builder", "image_digest": imageID,
		"physical_json": encode(object{"location": "DOCKER_ENGINE", "serverId": "builder",
			"engineId": engineID, "imageId": imageID, "hostKeyFingerprint": "pinned"}),
	}
}

func TestRegisteredImageAfterRetag(t *testing.T) {
	original := "sha256:" + strings.Repeat("a", 64)
	replacement := "sha256:" + strings.Repeat("b", 64)
	tag := "orders:release"
	for _, tc := range []struct {
		name, server, engine, fingerprint, recordedEngine string
		wantLink                                          bool
	}{
		{"recorded", "builder", "engine", "pinned", "engine", true},
		{"new daemon", "builder", "other", "pinned", "engine", false},
		{"unknown daemon", "builder", "", "pinned", "engine", false},
		{"changed host key", "builder", "engine", "other", "engine", false},
		{"another server", "other", "engine", "pinned", "engine", false},
		{"missing recorded daemon", "builder", "engine", "pinned", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			images := []dockerinventory.Image{{ID: original, EngineID: tc.engine}, {ID: replacement, EngineID: tc.engine, Tags: []string{tag}}}
			rows := []object{registeredImageRow(original, tc.recordedEngine, tag)}
			if err := linkImageRows(tc.server, tc.fingerprint, images, rows); err != nil {
				t.Fatal(err)
			}
			if tc.wantLink {
				if len(images[0].Artifacts) != 1 || images[0].Artifacts[0]["match"] != "IDENTITY" || images[0].Artifacts[0]["reference"] != original ||
					len(images[1].Artifacts) != 1 || images[1].Artifacts[0]["match"] != "TAG_CHANGED" {
					t.Fatal(images)
				}
			} else if len(images[0].Artifacts) != 0 || len(images[1].Artifacts) != 0 {
				t.Fatal(images)
			}
		})
	}
}

func TestLiveRetaggedBuild(t *testing.T) {
	old := os.Getenv("VEYOPS_TEST_HISTORICAL_IMAGE_ID")
	if old == "" {
		t.Skip("requires a pair of real builds that replaced the same tag")
	}
	reader, err := dockerinventory.Open("/var/run/docker.sock", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	images, err := reader.Images(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	engine := os.Getenv("VEYOPS_TEST_HISTORICAL_ENGINE")
	const tag = "veyops-history-test:release"
	if err = linkImageRows("builder", "pinned", images, []object{registeredImageRow(old, engine, tag)}); err != nil {
		t.Fatal(err)
	}
	var foundOriginal, foundMovedTag bool
	for _, image := range images {
		if image.ID == old {
			foundOriginal = !slices.Contains(image.Tags, tag) && len(image.Artifacts) == 1 && image.Artifacts[0]["match"] == "IDENTITY"
		} else if slices.Contains(image.Tags, tag) {
			foundMovedTag = len(image.Artifacts) == 1 && image.Artifacts[0]["match"] == "TAG_CHANGED"
		}
	}
	if !foundOriginal || !foundMovedTag {
		t.Fatalf("old identity %t, moved tag %t", foundOriginal, foundMovedTag)
	}
}
