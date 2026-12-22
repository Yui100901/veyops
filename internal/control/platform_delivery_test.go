package control

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/modules"
	"github.com/google/uuid"
)

// Both installations use the real product router and queue filter. The
// isolated Git server and two SSH homes are local to one subtest. No
// deployment is made to a user-configured server.
type deliveryScenario struct {
	preset, driver, clone, before, head string
	advance                             func() string
	proof                               object
}

func TestPlatformDelivery(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux with GNU tar, find, realpath and flock")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires Git HTTP backend")
	}
	for _, preset := range []string{"delivery", "full"} {
		t.Run(preset, func(t *testing.T) {
			controlDatabases(t, func(t *testing.T, driver, location string) {
				s := &deliveryScenario{driver: driver, preset: preset, proof: object{
					"driver": driver, "preset": preset, "scenario": "delivery",
					"roles": []string{"ADMIN", "developer", "tester", "publisher", "independent", "standby (history only)"},
				}}
				graphPathExercise(t, driver, location, s)
				if !t.Failed() {
					s.record(t)
				}
			})
		})
	}
}

func (s *deliveryScenario) install(t *testing.T, q *request) {
	t.Helper()
	manifest, err := modules.NewInstallation(s.preset)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := manifest.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	q.api.Plan = plan
	if !plan.Has("delivery") || !plan.Has("flows") || !plan.Has("operations") {
		t.Fatal(plan.Names())
	}
	for _, m := range []string{"mqtt", "wss", "https", "actions"} {
		if plan.Has(m) != (s.preset == "full") {
			t.Fatal(plan.Names())
		}
	}
	s.proof["modules"] = plan.Names()
}

// Prepare the version before it is inserted. Published definitions remain
// immutable. Build parameters are allowlisted, not copied from the push body.
func (s *deliveryScenario) repository(t *testing.T, f *ruleFixture, def object) {
	t.Helper()
	remote, before, advance := graphGitRemote(t)
	s.clone, s.before, s.advance = remote+"/team/App.git", before, advance
	key, repo := uuid.NewString(), uuid.NewString()
	sealed, err := f.q.api.Vault.Seal(map[string]string{"username": "git", "password": "fixture-git-first"})
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,?,'GIT_TOKEN',?,?,?,'user',0,0)", key, key, sealed.Ciphertext, sealed.Nonce, sealed.Tag)
	f.put(t, "insert into repositories(id,project_id,name,clone_url,default_branch,credential_id,created_at,updated_at) values(?,?,'App',?,'main',?,0,0)", repo, f.project, s.clone, key)
	flow := findObject(items(def["flows"]), "id", "producer")
	nodes := items(flow["nodes"])
	start := obj(at(nodes[0], "start"))
	start["sources"] = []any{object{"id": "watched", "repositoryId": repo, "ref": object{"kind": "BRANCH", "value": "main"}}}
	flow["nodes"] = []any{nodes[0], object{"id": "checkout", "type": "CHECKOUT", "name": "checkout"},
		object{"id": "producer-run", "type": "BUILD", "name": "build", "build": object{"buildCommand": `set -e
test "$(cat App/version)" = first
test "$VEYOPS_GIT_1_COMMIT_SHA" = "$(git -C App rev-parse HEAD)"
mkdir out
printf '%s' "$RELEASE" > out/readme
git -C App rev-parse HEAD > out/revision`}}, nodes[2]}
	flow["edges"] = []any{edge("producer", "checkout"), edge("checkout", "producer-run"), edge("producer-run", "producer-end")}
	// Check the exact commit survives the archive round trip on both deploys.
	for _, c := range []struct{ entry, step string }{{"qa", "qa-run"}, {"start", "shell"}} {
		target := findObject(items(def["flows"]), "id", c.entry)
		command := obj(findObject(items(target["nodes"]), "id", c.step)["shell"])
		command["command"] = field(command, "command") + ` && cp "$VEYOPS_ARTIFACT_VERSION/revision" "$HOME/` + c.entry + `-revision"`
	}
	f.put(t, "update execution_graphs set draft_json=? where id=?", encode(def), f.project)
	s.proof["projectId"], s.proof["repositoryId"], s.proof["builder"] = f.project, repo, f.server
}

func (s *deliveryScenario) push(t *testing.T, f *ruleFixture) string {
	t.Helper()
	hook := f.post(t, "", object{"kind": "WEBHOOK", "flowId": "producer", "name": "Main push", "enabled": true, "webhookProtocol": "GITEA", "sourceId": "watched",
		"parameterMappings": object{"input:RELEASE": object{"source": "VALUE", "value": "v1"}}}, 201)
	s.head = s.advance()
	if s.head == s.before {
		t.Fatal("no new revision")
	}
	id, key := field(hook, "id"), uuid.NewString()
	body := object{"ref": "refs/heads/main", "before": s.before, "after": s.head, "repository": object{"clone_url": s.clone, "full_name": "team/App"}}
	sign := hmac.New(sha256.New, []byte(field(hook, "secret")))
	sign.Write([]byte(encode(body)))
	headers := map[string]string{"X-Gitea-Event": "push", "X-Gitea-Signature": fmt.Sprintf("%x", sign.Sum(nil)), "X-Gitea-Delivery": key}
	invoke := func(status int) object {
		t.Helper()
		return ruleResponse(t, f.call(t, "POST", "graph-webhooks/"+id, body, headers), status)
	}
	signature := headers["X-Gitea-Signature"]
	headers["X-Gitea-Signature"] = strings.Repeat("0", 64)
	invoke(401)
	f.count(t, "execution_flow_runs where project_id=? and trigger_type='WEBHOOK'", 0, f.project)
	headers["X-Gitea-Signature"] = signature
	invoke(202)
	if invoke(200)["code"] != "DUPLICATE" {
		t.Fatal("duplicate Gitea delivery was not recognized")
	}
	var event, run, params string
	err := f.q.row("select id,run_id,resolved_inputs from execution_graph_trigger_events where trigger_id=? and run_id is not null", id).Scan(&event, &run, &params)
	if err != nil || !strings.Contains(params, `"input:RELEASE":"v1"`) {
		t.Fatal("missing release parameter", err)
	}
	f.count(t, "execution_flow_runs where project_id=? and trigger_type='WEBHOOK'", 1, f.project)
	f.count(t, "execution_flow_runs where id=? and inputs_json like ? and inputs_json like ?", 1, run, "%eventPinned%true%", "%"+s.head+"%")
	s.proof["push"] = object{"deliveryId": key, "eventId": event, "triggerId": id, "runId": run, "commit": s.head, "release": "v1"}
	return run
}

// Move only the expiry of an approved test record. Never shorten a worker
// lease or change the host's clock, even when several jobs share the runner.
func (s *deliveryScenario) expireApproval(t *testing.T, f *ruleFixture, id string) {
	t.Helper()
	r, err := f.q.releaseRequestByID(id)
	if err != nil || r.Status != "APPROVED" || r.ExpiresAt <= now() {
		t.Fatal("expected a live approval", err)
	}
	r.ExpiresAt = now() - 1
	f.put(t, "update system_settings set value_json=? where key=?", encode(r), releaseRequestPrefix+id)
	s.proof["expired"] = id
}

func (s *deliveryScenario) evidence(t *testing.T, f *ruleFixture, id, run string) object {
	t.Helper()
	r, err := f.q.releaseRequestByID(id)
	if err != nil || r.RunID != run || r.Status != "EXECUTED" || r.ReviewerID == r.RequesterID || r.ReviewerID == "" || r.RequesterID == "" || len(r.ArtifactIDs) != 1 {
		t.Fatal("missing approval association", err)
	}
	events, err := f.q.rows("select id,action from audit_logs where resource_id=? and resource_type='release-approval' order by action", id)
	if err != nil || len(events) != 3 {
		t.Fatal("missing audit events", err, len(events))
	}
	for i, k := range []string{"release.approve", "release.execute", "release.request"} {
		if field(events[i], "action") != k {
			t.Fatal("missing " + k)
		}
	}
	return object{"approvalId": id, "runId": run, "artifactId": r.ArtifactIDs[0], "audit": events}
}

func (s *deliveryScenario) finish(t *testing.T, f *ruleFixture, source, dest string) {
	t.Helper()
	for _, item := range [][3]string{{source, "qa", "v1"}, {source, "qa-revision", s.head}, {dest, "active", "v1"}, {dest, "start-revision", s.head}} {
		b, err := os.ReadFile(filepath.Join(item[0], item[1]))
		if err != nil || strings.TrimSpace(string(b)) != item[2] {
			t.Fatal("wrong deployed "+item[1], err)
		}
	}
	for _, k := range []string{"initial", "rollback"} {
		if at(s.proof, k, "artifactId") != s.proof["buildArtifact"] {
			t.Fatal("wrong artifact", k)
		}
	}
	if at(s.proof, "broken", "artifactId") != s.proof["failedArtifact"] {
		t.Fatal("wrong broken release")
	}
	f.count(t, "execution_node_runs where run_id=? and node_type in ('CHECKOUT','BUILD') and status='SUCCESS'", 2, at(s.proof, "push", "runId"))
	f.count(t, "audit_logs where resource_id=? and action='release.execute'", 0, s.proof["expired"])
	f.count(t, "tasks where payload_json like '%fixture-git-first%'", 0)
	actual := ruleResponse(t, f.call(t, "GET", "modules", nil, nil), 200)
	if encode(f.q.api.Plan.Names()) != encode(actual["enabled"]) {
		t.Fatal("module list changed")
	}
	s.proof["healthChecks"], s.proof["businessChecks"] = 4, 4
	s.proof["target"] = f.server
}

func (s *deliveryScenario) record(t *testing.T) {
	t.Helper()
	t.Logf("PASS %s %s delivery %s", s.driver, s.preset, encode(s.proof))
	if root := os.Getenv("VEYOPS_SCENARIO_DIR"); root != "" {
		if !filepath.IsAbs(root) {
			t.Fatal("VEYOPS_SCENARIO_DIR must be absolute")
		}
		out, err := os.OpenFile(filepath.Join(root, s.driver+"-"+s.preset+"-delivery.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintln(out, encode(s.proof)); err != nil {
			out.Close()
			t.Fatal(err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
