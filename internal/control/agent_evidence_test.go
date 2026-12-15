package control

import (
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/tasklog"
	"github.com/google/uuid"
)

func TestAgentRepositoryEvidence(t *testing.T) {
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git fixture unavailable")
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=demo", "GIT_AUTHOR_EMAIL=test@example.test", "GIT_COMMITTER_NAME=demo", "GIT_COMMITTER_EMAIL=test@example.test")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(b))
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-b", "main", "app")
	if err := os.WriteFile(filepath.Join(dir, "app", "package.json"), []byte(`{"scripts":{"build":"private-body"},"dependencies":{"vite":"private-url"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	git("-C", "app", "add", ".")
	git("-C", "app", "commit", "-m", "private-commit")
	sha := git("-C", "app", "rev-parse", "HEAD")
	git("-C", "app", "checkout", "-b", "release/example")
	git("-C", "app", "commit", "--allow-empty", "-m", "second-branch")
	releaseSHA := git("-C", "app", "rev-parse", "HEAD")
	git("-C", "app", "checkout", "main")
	git("clone", "--bare", "app", "app.git")
	backend := &cgi.Handler{Path: bin, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		q := f.q
		q.token = f.token
		project, repo := uuid.NewString(), uuid.NewString()
		var drift atomic.Bool
		var reads atomic.Int32
		remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reads.Add(1)
			if drift.CompareAndSwap(true, false) {
				if _, err := q.api.Database.Exec("update repositories set updated_at=2"); err != nil {
					t.Error(err)
				}
			}
			backend.ServeHTTP(w, r)
		}))
		defer remote.Close()
		f.post(t, "providers", object{"name": "provider", "model": "fixture", "baseUrl": "https://example.test/v1", "apiKey": "agent-key-test", "enabled": true, "timeoutSeconds": 10}, 201)
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'test','test','u',1,1)", project)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'app',?,1,1)", repo, project, remote.URL+"/app.git")
		turn, err := q.startChat(chatInput{project: project, text: "build"})
		if err != nil {
			t.Fatal(err)
		}
		args := object{"projectId": project, "repositoryId": repo}
		call := agentToolCall{ID: "read"}
		call.Function.Name, call.Function.Arguments = adviseProjectTool, encode(args)
		response, err := turn.dispatch(q, call)
		if err != nil || !strings.Contains(response, sha) || !strings.Contains(response, "vite") || strings.Contains(response, "private-") || strings.Contains(response, remote.URL) {
			t.Fatal(err, response)
		}
		before := reads.Load()
		replay, err := turn.dispatch(q, call)
		if err != nil || replay != response || reads.Load() != before {
			t.Fatal("duplicate git retrieval", err)
		}
		var n int
		if err := q.row("select count(*) from audit_logs where action='ai.repository_analysis'").Scan(&n); err != nil || n != 1 {
			t.Fatal(err, n)
		}
		draft := object{"name": "site", "projectId": project, "repositoryId": repo, "buildCommand": "npm run build"}
		result, err := turn.graphSuggestion(q, draft, nil)
		if err != nil || !strings.Contains(encode(result), sha) {
			t.Fatal("unbound source", err, result)
		}
		draft["ref"] = object{"kind": "BRANCH", "value": "main"}
		if _, err = turn.graphSuggestion(q, draft, nil); err == nil {
			t.Fatal("floating reference after analysis")
		}
		delete(draft, "ref")
		rule := object{"name": "main push", "kind": "WEBHOOK", "webhookProtocol": "GITEA"}
		draft["triggers"] = []any{rule}
		tracked, err := turn.graphSuggestion(q, draft, nil)
		if err != nil {
			t.Fatal(err)
		}
		d, _ := parseObject(encode(tracked["definition"]))
		if len(items(d["trackedBranches"])) != 1 || len(items(d["triggers"])) != 1 {
			t.Fatalf("missing branch trigger %v", d)
		}
		nodes := items(at(d, "canvas", "nodes"))
		src := items(at(nodes[0], "start", "sources"))[0]
		if at(src, "ref", "kind") != "BRANCH" || at(src, "ref", "value") != "main" || at(items(d["trackedBranches"])[0], "commitSha") != sha || at(items(d["triggers"])[0], "ref") != "refs/heads/main" || reads.Load() != before {
			t.Fatalf("incorrect branch trigger %v", d)
		}
		rule["ref"] = "refs/heads/different"
		if _, err = turn.graphSuggestion(q, draft, nil); err == nil {
			t.Error("trigger on uninspected branch")
		}
		// Compare the requested release branch with main after inspecting both.
		// Neither a later default lookup nor an omitted rule ref may retarget it.
		turn.text = "监听 release/example 分支的推送，收到 Webhook 时构建"
		if _, err = turn.adviseProject(q, object{"projectId": project, "repositoryId": repo, "branch": "release/example"}); err != nil {
			t.Fatal(err)
		}
		if _, err = turn.adviseProject(q, args); err != nil {
			t.Fatal(err)
		}
		delete(rule, "ref")
		tracked, err = turn.graphSuggestion(q, draft, nil)
		if err != nil {
			t.Fatal(err)
		}
		d, _ = parseObject(encode(tracked["definition"]))
		if at(items(d["triggers"])[0], "ref") != "refs/heads/release/example" || at(items(d["trackedBranches"])[0], "commitSha") != releaseSHA {
			t.Fatal("last default lookup silently retargeted webhook")
		}
		rule["ref"] = "main"
		if _, err = turn.graphSuggestion(q, draft, nil); err == nil {
			t.Fatal("accepted default branch instead of user's explicit branch")
		}
		turn.text = "创建推送触发"
		delete(rule, "ref")
		if _, err = turn.graphSuggestion(q, draft, nil); err == nil {
			t.Fatal("guessed between two inspected branches")
		}
		rule["ref"] = "release/example"
		if _, err = turn.graphSuggestion(q, draft, nil); err != nil {
			t.Fatal(err)
		}
		if _, err = turn.adviseProject(q, object{"projectId": project, "repositoryId": repo, "commitSha": sha}); err != nil {
			t.Fatal(err)
		}
		if _, err = turn.graphSuggestion(q, draft, nil); err == nil {
			t.Fatal("used stale floating branch after commit pin")
		}
		delete(draft, "triggers")
		drift.Store(true)
		if _, err = turn.adviseProject(q, args); err == nil {
			t.Fatal("accepted stale repository")
		}
		if _, err = turn.graphSuggestion(q, draft, nil); err == nil {
			t.Fatal("accepted stale analysis")
		}
		turn.page = object{"kind": "REPOSITORY", "repositoryId": repo, "commitSha": sha}
		for _, invalid := range []object{
			{"projectId": project, "repositoryId": repo, "branch": "dev"},
			{"projectId": project, "repositoryId": repo, "commitSha": strings.Repeat("a", 40)},
			{"projectId": project, "repositoryId": repo, "cloneUrl": remote.URL},
			{"projectId": project, "repositoryId": uuid.NewString()},
		} {
			if _, err = turn.repositoryGrant(q, invalid); err == nil {
				t.Fatal("accepted invalid scope", invalid)
			}
		}
		if r := f.do("PATCH", "policies", object{"mode": "CONFIRM", "projectId": project, "deniedActions": []string{adviseProjectTool}}); r.Code != 200 {
			t.Fatal(r.Body.String())
		}
		if _, err = turn.repositoryGrant(q, args); err == nil {
			t.Fatal("project policy ignored")
		}
	})
}

func TestAgentDeploymentDiagnosis(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		q := f.q
		q.user = User{ID: "u", Role: "ADMIN"}
		task, project := uuid.NewString(), uuid.NewString()
		key := "logs/" + task + ".log"
		if _, err := tasklog.Append(taskLogDir(), key, "", []byte("manifest unknown"+strings.Repeat(".", 300000)+"private-entry: npm: command not found")); err != nil {
			t.Fatal(err)
		}
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'test','test','u',1,1)", project)
		f.put(t, "insert into tasks(id,task_type,status,project_id,created_by,payload_json,log_file_key,created_at,updated_at) values(?,'PIPELINE','FAILED',?,'u','{}',?,1,1)", task, project, key)
		f.put(t, "insert into task_steps(id,task_id,execution_target_key,step_key,step_order,step_type,status,exit_code) values(?,?,'private-server','node:private-name',1,'BUILD','FAILED',127)", uuid.NewString(), task)
		turn := chatTurn{}
		args := object{"taskId": task}
		diagnosis, err := turn.readTool(q, diagnoseTool, args)
		if err != nil {
			t.Fatal(err)
		}
		body := encode(diagnosis)
		if !strings.Contains(body, "BUILD") || !strings.Contains(body, "127") || strings.Count(body, "MISSING_TOOL") != 1 || strings.Contains(body, "private-") || strings.Contains(body, "IMAGE_PULL") {
			t.Fatal(body)
		}
		turn.page = object{"kind": "TASK", "taskId": uuid.NewString()}
		if _, err := turn.readTool(q, diagnoseTool, args); err == nil {
			t.Fatal("accepted wrong task")
		}
		turn.page = nil
		if r := f.do("PATCH", "policies", object{"mode": "CONFIRM", "projectId": project, "deniedActions": []string{diagnoseTool}}); r.Code != 200 {
			t.Fatal(r.Body.String())
		}
		if _, err := turn.readTool(q, diagnoseTool, args); err == nil {
			t.Fatal("project policy ignored in unbound conversation")
		}
	})
	if got := diagnoseFailure("NEEDS_ATTENTION", "npm: not found", true); len(got) != 1 || got[0].Code != "STATE_UNCERTAIN" {
		t.Fatal(got)
	}
	if got := diagnoseFailure("TIMED_OUT", "EADDRINUSE", false); len(got) != 2 || got[1].Code != "TIMEOUT" {
		t.Fatal(got)
	}
	if got := diagnoseFailure("SUCCESS", "EADDRINUSE", true); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAgentInspectionBoundaries(t *testing.T) {
	out := agentHostFacts("os=ubuntu\npassword=private-token\ninit=systemd\nnodeVersion=private-token\nuid=0\nfreeKiB=12\nprobeComplete=1\n")
	if out["os"] != "ubuntu" || out["freeKiB"] != "12" || strings.Contains(encode(out), "private-token") {
		t.Fatal(out)
	}
	if agentHostFacts("uid=0\n") != nil || agentHostFacts("uid=0\nuid=1\nprobeComplete=1\n") != nil {
		t.Fatal("incomplete or contradictory probe")
	}
	host := uuid.NewString()
	turn := chatTurn{page: object{"kind": "COMMAND_TARGETS", "serverIds": []any{host}}}
	for _, args := range []object{
		{"serverIds": []any{host, uuid.NewString()}},
		{"serverIds": []any{host, host}},
		{"serverIds": []any{host}, "command": "echo unsafe"},
		{"serverIds": []any{}},
	} {
		if _, err := turn.inspectionTargets(&request{}, args); err == nil {
			t.Fatal("unscoped target", args)
		}
	}
	turn.page = object{"kind": "TASK", "taskId": uuid.NewString()}
	if _, allowed := turn.tools(); allowed[inspectTool] {
		t.Fatal("inspection offered outside page")
	}
}
