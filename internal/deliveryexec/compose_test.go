package deliveryexec

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	moby "github.com/moby/moby/client"
)

type testInstance struct {
	ID, Name, Image, Reference, State string
	Labels                            map[string]string
	Exit                              int
}

func TestComposeRelease(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	spec := json.RawMessage(`{"Image":"demo/web:v1","Labels":{"com.docker.compose.project":"web","com.docker.compose.service":"app","io.veyops.compose.managed":"1"},"HostConfig":{"Mounts":[]},"NetworkingConfig":{"EndpointsConfig":{}}}`)
	plan := Binding{EngineID: "engine1", Pins: map[string]string{"demo/web:v1": digest}, Plan: Plan{Project: "web", Services: []Service{{Name: "app", Image: "demo/web:v1", Spec: spec}}}}
	containers := map[string]*testInstance{}
	creates := 0
	failStart := ""
	handler := func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/v1.49")
		w.Header().Set("Content-Type", "application/json")
		respond := func(v any) { json.NewEncoder(w).Encode(v) }
		switch {
		case p == "/info":
			respond(map[string]any{"ID": "engine1"})
		case strings.HasPrefix(p, "/images/"):
			respond(map[string]string{"Id": digest})
		case p == "/containers/json":
			rows := []any{}
			for _, c := range containers {
				rows = append(rows, map[string]any{"Id": c.ID, "Labels": c.Labels})
			}
			respond(rows)
		case p == "/containers/create":
			var in struct {
				Image  string
				Labels map[string]string
			}
			json.NewDecoder(r.Body).Decode(&in)
			creates++
			id := fmt.Sprintf("%064x", creates)
			containers[id] = &testInstance{id, "/" + r.URL.Query().Get("name"), digest, in.Image, "created", in.Labels, 0}
			w.WriteHeader(201)
			respond(map[string]string{"Id": id})
		case strings.HasPrefix(p, "/containers/"):
			parts := strings.Split(strings.TrimPrefix(p, "/containers/"), "/")
			var c *testInstance
			for _, x := range containers {
				if x.ID == parts[0] || x.Name == "/"+parts[0] {
					c = x
					break
				}
			}
			if c == nil {
				w.WriteHeader(404)
				respond(map[string]string{"message": "not found"})
				return
			}
			if len(parts) == 1 && r.Method == "DELETE" {
				delete(containers, c.ID)
				w.WriteHeader(204)
				return
			}
			switch parts[1] {
			case "json":
				respond(map[string]any{"Id": c.ID, "Name": c.Name, "Image": c.Image, "Config": map[string]any{"Image": c.Reference, "Labels": c.Labels}, "State": map[string]any{"Status": c.State, "Running": c.State == "running", "ExitCode": c.Exit}, "HostConfig": map[string]any{}})
			case "rename":
				c.Name = "/" + r.URL.Query().Get("name")
				w.WriteHeader(204)
			case "start":
				if c.ID == failStart {
					w.WriteHeader(500)
					respond(map[string]string{"message": "failed"})
					return
				}
				c.State = "running"
				w.WriteHeader(204)
			case "stop":
				c.State = "exited"
				w.WriteHeader(204)
			default:
				t.Errorf("unexpected %s", p)
				w.WriteHeader(400)
			}
		default:
			t.Errorf("unexpected %s", p)
			w.WriteHeader(400)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(handler))
	defer server.Close()
	c, e := moby.New(moby.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), moby.WithAPIVersion("1.49"))
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	connect := func(ctx context.Context, f func(*moby.Client) error) error { return f(c) }
	for i := 0; i < 2; i++ {
		if err := Apply(t.Context(), plan, connect); err != nil {
			t.Fatal(err)
		}
	}
	if creates != 1 {
		t.Fatal("recreated an identical container")
	}
	ok, e := ComposeHealth(t.Context(), c, plan)
	if e != nil || !ok {
		t.Fatal(ok, e)
	}
	first := fmt.Sprintf("%064x", 1)
	containers[first].Labels[hashLabel] = "old-config"
	failStart = fmt.Sprintf("%064x", 2)
	if err := Apply(t.Context(), plan, connect); err == nil {
		t.Fatal("start failure reported success")
	}
	if creates != 2 || len(containers) != 1 || containers[first].State != "running" || containers[first].Name != "/web-app-1" {
		t.Fatal("old instance was not restored", containers)
	}
	plan.Pins["demo/web:v1"] = "sha256:" + strings.Repeat("f", 64)
	if err := Apply(t.Context(), plan, connect); err == nil || creates != 2 {
		t.Fatal("image drift was not fenced")
	}
	if ok, e := ComposeHealth(t.Context(), c, plan); e == nil || ok {
		t.Fatal("old image accepted as healthy")
	}
}
