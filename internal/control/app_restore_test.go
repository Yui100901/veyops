package control

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/google/uuid"
)

func TestAppRestorePlanAndRun(t *testing.T) {
	owner, prior := uuid.NewString(), uuid.NewString()
	image := "sha256:" + strings.Repeat("a", 64)
	source := strings.Repeat("b", 64)
	candidate := strings.Repeat("c", 64)
	serverID := strings.Repeat("d", 64)
	var portInUse, residue, changed, started atomic.Bool
	var creates atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.48")
		w.Header().Set("Content-Type", "application/json")
		switch strings.TrimPrefix(r.URL.Path, "/v1.48") {
		case "/_ping":
			fmt.Fprint(w, "OK")
		case "/version":
			fmt.Fprint(w, `{"Os":"linux","Arch":"amd64"}`)
		case "/containers/json":
			fmt.Fprintf(w, `[{"Id":%q,"State":"exited","Names":["/old"],"Mounts":[{"Type":"bind","Source":"/srv/files","RW":true},{"Type":"bind","Source":"/etc","RW":true}]}]`, serverID)
		case "/containers/" + serverID + "/json":
			port := "9001"
			if portInUse.Load() {
				port = "8000"
			}
			fmt.Fprintf(w, `{"Id":%q,"HostConfig":{"PortBindings":{"80/tcp":[{"HostIp":"0.0.0.0","HostPort":%q}]}}}`, serverID, port)
		case "/networks":
			fmt.Fprint(w, `[{"Id":"private-net","Name":"test","Driver":"bridge","Scope":"local"}]`)
		case "/volumes":
			label := ""
			if residue.Load() {
				label = "helper-" + prior
			}
			fmt.Fprintf(w, `{"Volumes":[{"Name":"external","Scope":"local","Driver":"local","CreatedAt":"old","Labels":{"io.veyops.app-transfer":%q}}]}`, label)
		case "/volumes/external":
			when := "old"
			if changed.Load() {
				when = "new"
			}
			fmt.Fprintf(w, `{"Name":"external","Scope":"local","Driver":"local","CreatedAt":%q,"Labels":{"io.veyops.app-transfer":""}}`, when)
		case "/images/" + image + "/json":
			fmt.Fprintf(w, `{"Id":%q,"Os":"linux","Architecture":"amd64"}`, image)
		case "/containers/create":
			var body object
			if json.NewDecoder(r.Body).Decode(&body) != nil || r.URL.Query().Get("name") != "copy-service" || body["Image"] != image || at(body, "Labels", transferOwnerLabel) != owner || at(body, "HostConfig", "NetworkMode") != "test" || at(body, "NetworkingConfig", "EndpointsConfig", "test", "NetworkID") != "private-net" {
				t.Errorf("unexpected creation options")
			}
			if creates.Add(1) != 1 {
				t.Error("duplicate container")
			}
			fmt.Fprintf(w, `{"Id":%q}`, candidate)
		case "/containers/" + candidate + "/json":
			state := "created"
			if started.Load() {
				state = "running"
			}
			fmt.Fprintf(w, `{"Id":%q,"Image":%q,"Config":{"Labels":{"io.veyops.app-transfer":%q}},"State":{"Running":%t,"Status":%q}}`, candidate, image, owner, started.Load(), state)
		case "/containers/" + candidate + "/start":
			started.Store(true)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	c, err := dockerendpoint.Open("/var/run/docker.sock", func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	m := object{
		"engine":   "source",
		"images":   []object{{"id": image, "platform": "linux/amd64"}},
		"volumes":  []object{{"name": "db", "driver": "local"}},
		"networks": []object{{"name": "private", "driver": "bridge", "internal": false}},
		"containers": []object{{
			"id": source, "name": "service", "image": image, "running": true, "readonlyRoot": true,
			"config":   object{"Env": []string{"TEST_PASSWORD=should-be-private"}},
			"networks": []object{{"name": "private", "aliases": []string{"server"}}},
			"ports":    []object{{"port": "80/tcp", "ip": "", "host": "8080"}},
			"mounts": []object{
				{"kind": "bind", "target": "/var/files", "source": "/srv/uploads", "rw": true},
				{"kind": "named", "source": "db", "target": "/var/db", "rw": true},
			},
		}},
	}
	options := object{
		"prefix": "copy", "start": true, "empty": false,
		"volumeMap": object{"db": "external"}, "networkMap": object{"private": "test"},
		"bindMap": object{"/srv/uploads": "/srv/files"},
		"portMap": object{"service/80/tcp//8080": object{"ip": "127.0.0.1", "host": "8000"}},
	}
	plan := func(o object) (*appRestorePlan, error) {
		input, err := readRestoreOptions(o)
		if err != nil {
			return nil, err
		}
		return planAppRestore(t.Context(), c, m, o, input, owner, "target", prior)
	}
	for k, v := range (object{"networkMap": object{"private": "host"}, "bindMap": object{"/srv/uploads": "/etc"}, "volumeMap": object{"db": "bad"}, "prefix": "..", "portMap": object{"service/80/tcp//8080": object{"ip": "127.0.0.1", "host": "70000"}}}) {
		test := maps.Clone(options)
		test[k] = v
		if p, err := plan(test); err == nil && len(p.blocks) == 0 {
			t.Fatalf("accepted invalid %s", k)
		}
	}
	residue.Store(true)
	if _, err := plan(options); err == nil {
		t.Fatal("retry accepted old helper")
	}
	residue.Store(false)
	portInUse.Store(true)
	if p, err := plan(options); err != nil || len(p.blocks) == 0 {
		t.Fatalf("missed stopped container port: %v", err)
	}
	portInUse.Store(false)
	p, err := plan(options)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.blocks) > 0 || strings.Contains(encode(p.preview), "should-be-private") || strings.Contains(encode(p.preview), "/etc") {
		t.Fatal("blocked restore or unsafe preview", p.blocks)
	}
	next, err := plan(options)
	if err != nil || p.preview["fingerprint"] != next.preview["fingerprint"] {
		t.Fatal("unstable plan", err)
	}
	history := map[string]string{}
	journal := func(k, n, state, detail string) error { history[k+"/"+n] = state; return nil }
	valid := func() error { return nil }
	changed.Store(true)
	if err = p.run(t.Context(), c, t.TempDir(), valid, journal); err == nil || creates.Load() != 0 {
		t.Fatal("accepted replaced volume")
	}
	changed.Store(false)
	revoked := errors.New("lease revoked")
	if err = p.run(t.Context(), c, t.TempDir(), func() error { return revoked }, journal); !errors.Is(err, revoked) || creates.Load() != 0 {
		t.Fatal("lost lease allowed a write", err)
	}
	if err = p.run(t.Context(), c, t.TempDir(), valid, journal); err != nil {
		t.Fatal(err)
	}
	if !started.Load() || creates.Load() != 1 || history["container/copy-service"] != "RUNNING" || history["volume/db"] != "EXTERNAL" {
		t.Fatal(history)
	}
}

func TestAppRestoreDropsArchiveTags(t *testing.T) {
	var archive, out bytes.Buffer
	compressed := gzip.NewWriter(&archive)
	tw := tar.NewWriter(compressed)
	config := strings.Repeat("a", 64) + ".json"
	for name, body := range map[string]string{
		"index.json": "contains-tag", "repositories": "contains-tag",
		"manifest.json": fmt.Sprintf(`[{"Config":%q,"RepoTags":["prod:latest"],"Layers":[]}]`, config),
		config:          "{}",
	} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(body)), Mode: 0600}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), compressed.Close()); err != nil {
		t.Fatal(err)
	}
	if err := writeRestoreImage(t.Context(), &archive, &out); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&out)
	seen := map[string]bool{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if h.Name == "manifest.json" && (!bytes.Contains(body, []byte(`"RepoTags":[]`)) || bytes.Contains(body, []byte("prod:latest"))) {
			t.Fatal(string(body))
		}
		seen[h.Name] = true
	}
	if len(seen) != 2 || !seen[config] || !seen["manifest.json"] {
		t.Fatal(seen)
	}
}
