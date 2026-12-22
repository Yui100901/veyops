package control

import (
	"crypto/sha256"
	"fmt"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

type migrationSample struct {
	name, slug, output, content, commit string
}

func (s migrationSample) digest() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s.content)))
}

// Both builders fetch the same commit from the same read-only Git server.
// The only inputs are the checked-in, synthetic samples. No job is imported.
func TestMigrationPilot(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("pilot requires Git")
	}
	for _, tool := range []string{"python3", "install", "/bin/sh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("pilot requires " + tool)
		}
	}
	t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "UPSTREAM")
	samples := []migrationSample{
		{name: "site-check", slug: "site", output: "out/index.html", content: "<!doctype html><title>Site</title><main>ready</main>\n"},
		{name: "catalog-package", slug: "catalog", output: "out/catalog.json", content: `{"flavor": "canary", "items": ["stable", "preview"], "verbose": true}` + "\n"},
	}
	root := t.TempDir()
	t.Setenv("GIT_AUTHOR_DATE", "2025-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2025-01-01T00:00:00Z")
	for i, s := range samples {
		dir := filepath.Join(root, s.name+".git")
		fixtureGit(t, root)("init", "-q", "-b", "main", dir)
		data, err := os.ReadFile(filepath.Join("testdata", "migration", s.name, "build.py"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "build.py"), data, 0600); err != nil {
			t.Fatal(err)
		}
		run := fixtureGit(t, dir)
		run("add", "build.py")
		run("commit", "-qm", s.name)
		samples[i].commit = run("rev-parse", "HEAD")
	}
	host := httptest.NewServer(&cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
	defer host.Close()
	verify := func(targetURL string) int {
		var deliveries int
		controlDatabases(t, func(t *testing.T, driver, location string) {
			p := newPilotGraph(t, driver, location)
			target := uuid.NewString()
			p.host(t, target)
			p.worker(t)
			for _, sample := range samples {
				t.Run(sample.name, func(t *testing.T) {
					sample.verify(t, p, host.URL, target, targetURL)
					if sample.slug == "catalog" {
						deliveries++
					}
				})
			}
		})
		return deliveries
	}
	if war := os.Getenv("VEYOPS_TEST_JENKINS_WAR"); war != "" {
		runJenkinsSamples(t, war, host.URL, samples, verify)
	} else {
		verify("")
	}
}

func (s migrationSample) verify(t *testing.T, p *pilotGraph, base, target, targetURL string) {
	project := ruleResponse(t, p.call(t, "POST", "projects", object{"name": s.name, "slug": s.name, "initialCanvas": "EMPTY"}, nil), 201)
	p.project = field(project, "id")
	path := "projects/" + p.project + "/"
	p.base = path + "execution-graph/"
	repo := ruleResponse(t, p.call(t, "POST", path+"repositories", object{"name": s.name, "cloneUrl": base + "/" + s.name + ".git"}, nil), 201)
	def := ruleResponse(t, p.call(t, "POST", path+"artifact-definitions", object{"name": s.slug, "slug": s.slug, "kind": "FILE", "relativePath": s.name + "/" + s.output}, nil), 201)
	args := object{
		"name": s.name, "serverIds": []string{p.server}, "repositoryId": repo["id"],
		"ref": object{"kind": "COMMIT", "value": s.commit}, "artifactIds": []string{field(def, "id")},
		"buildCommand": `test "$VEYOPS_GIT_COMMIT_SHA" = ` + s.commit + ` && test "$PWD" = "$VEYOPS_WORKSPACE/$VEYOPS_GIT_1_DIRECTORY" && python3 -I build.py`,
	}
	template := "BUILD_ONLY"
	distribute := s.slug == "catalog"
	if distribute {
		template = "BUILD_DISTRIBUTE"
		deploy := `test -n "$VEYOPS_UPSTREAM_RUN_ID" && install -m 600 "$VEYOPS_ARTIFACT_CATALOG" "$HOME/catalog.json"`
		if targetURL != "" {
			deploy += ` && python3 -I -c 'import pathlib, sys, urllib.request as u; assert u.urlopen(u.Request(sys.argv[1], data=pathlib.Path(sys.argv[2]).read_bytes(), method="PUT"), timeout=10).status == 201' ` + targetURL + ` "$HOME/catalog.json"`
		}
		args["downstream"] = []object{{
			"name": "test-b", "serverIds": []string{target}, "artifactSlugs": []string{s.slug},
			"deployCommand":    deploy,
			"postDeployChecks": []object{{"name": "catalog-ready", "command": `python3 -I -c 'import json, sys; data = json.load(open(sys.argv[1])); assert data["flavor"] == "canary" and "preview" in data["items"] and data["verbose"] is True' "$HOME/catalog.json"`}},
		}}
	}
	body := object{"expectedRevision": 1, "templateId": template, "parameters": args}
	body["previewKey"] = p.post(t, "draft/templates/preview", body, 200)["previewKey"]
	p.count(t, "execution_graphs where project_id=? and revision=1 and published_version is null", 1, p.project)
	saved := p.post(t, "draft/templates/append", body, 201)
	p.count(t, "execution_graphs where project_id=? and revision=2 and published_version is null", 1, p.project)
	p.count(t, "execution_graph_triggers where project_id=? and enabled=1", 0, p.project)
	p.count(t, "execution_flow_runs where project_id=?", 0, p.project)

	// Editing the existing start node and publishing require separate requests.
	var raw string
	if err := p.q.row("select draft_json from execution_graphs where project_id=?", p.project).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	draft, err := parseObject(raw)
	if err != nil {
		t.Fatal(err)
	}
	id := field(saved, "startId")
	start := obj(findObject(items(at(draft, "canvas", "nodes")), "id", id)["start"])
	start["scheduling"] = object{"mode": "FIFO", "scope": "FLOW"}
	request := object{"version": 1}
	if distribute {
		start["parameters"] = []any{
			object{"key": "FLAVOR", "kind": "SELECT", "options": []any{"basic", "canary"}, "defaultValue": "basic"},
			object{"key": "VERBOSE", "kind": "BOOLEAN", "defaultValue": false},
		}
		request["inputs"] = object{"parameters": object{"input:FLAVOR": "canary", "input:VERBOSE": true}}
	}
	edited := ruleResponse(t, p.call(t, "PUT", p.base+"draft", object{"definition": draft, "expectedRevision": saved["revision"]}, nil), 200)
	p.post(t, "publish", object{"expectedRevision": edited["revision"]}, 201)
	setDelivery := func(enabled bool) {
		rule := obj(items(saved["triggers"])[0])
		cfg := object{"kind": "UPSTREAM", "name": rule["name"], "flowId": rule["flowId"], "upstreamFlowId": id, "upstreamStatus": "SUCCESS", "enabled": enabled, "version": 1}
		ruleResponse(t, p.call(t, "PATCH", p.base+"triggers/"+field(rule, "id"), cfg, nil), 200)
	}
	if distribute {
		p.count(t, "execution_graph_triggers where project_id=? and enabled=0", 1, p.project)
		setDelivery(true)
	}
	entry := "flows/" + id + "/"
	preview := p.post(t, entry+"preview", request, 201)
	request["expectedConfigurationHash"] = preview["configurationHash"]
	request["idempotencyKey"] = uuid.NewString()
	begin := time.Now()
	run := p.post(t, entry+"run", request, 201)
	p.wait(t, run, "SUCCESS")
	buildTime := time.Since(begin)
	p.count(t, "artifacts where graph_run_id=? and source_commit=? and checksum=? and verification_status='AVAILABLE'", 1, run["id"], s.commit, s.digest())
	if distribute {
		for range 2 {
			if err := p.q.api.GraphTriggerSweep()(t.Context(), now()+1000); err != nil {
				t.Fatal(err)
			}
		}
		children, err := p.q.rows("select id from execution_flow_runs where project_id=? and trigger_type='UPSTREAM'", p.project)
		if err != nil || len(children) != 1 {
			t.Fatalf("expected one delivery: %v %v", children, err)
		}
		p.wait(t, children[0], "SUCCESS")
		payload, err := os.ReadFile(filepath.Join(p.homes[target], "catalog.json"))
		if err != nil || string(payload) != s.content {
			t.Fatalf("isolated delivery mismatch: %v %q", err, payload)
		}
		if _, err := os.Stat(filepath.Join(p.homes[p.server], "catalog.json")); !os.IsNotExist(err) {
			t.Fatal("delivery must not write to the builder")
		}
	}
	t.Logf("Veyops %s commit=%s sha256=%s build=%dms total=%dms", s.name, s.commit, s.digest(), buildTime.Milliseconds(), time.Since(begin).Milliseconds())
	if distribute {
		setDelivery(false)
		p.count(t, "execution_graph_triggers where project_id=? and enabled=1", 0, p.project)
		p.count(t, "execution_flow_runs where project_id=? and finished_at is null", 0, p.project)
		// Another successful build after the pause must not produce an extra write.
		request["idempotencyKey"] = uuid.NewString()
		p.wait(t, p.post(t, entry+"run", request, 201), "SUCCESS")
		if err := p.q.api.GraphTriggerSweep()(t.Context(), now()+1000); err != nil {
			t.Fatal(err)
		}
		p.count(t, "execution_flow_runs where project_id=? and trigger_type='UPSTREAM'", 1, p.project)
	}
}
