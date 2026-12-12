package control

import (
	"context"
	"database/sql"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/tasklog"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
)

func TestAgentRepair(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		api := f.q.api
		if err := api.SeedPlans(t.Context()); err != nil {
			t.Fatal(err)
		}
		project, service, env := seedFailureSettings(t, f)
		cred, host := uuid.NewString(), uuid.NewString()
		f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'ssh','SSH_PASSWORD','x','private-nonce','x','u',0,0)", cred)
		f.put(t, "insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'original','fixture.invalid','ops',?,'fp',0,0)", host, cred)
		f.put(t, "insert into service_environment_configs(id,service_id,environment_id,target_selection_json,created_at,updated_at) values(?,?,?,?,0,0)", uuid.NewString(), service, env, encode(object{"serverIds": []string{host}}))
		f.put(t, "update ai_failure_settings set component='node'")
		f.put(t, "update servers set automatic_execution_credential_nonce='private-nonce' where id=?", host)
		targets, err := f.q.sshTargets([]string{host})
		if err != nil {
			t.Fatal(err)
		}
		setPolicy := func(policy object) {
			t.Helper()
			if res := f.do("PATCH", "policies", policy); res.Code != 200 {
				t.Fatal(res.Body.String())
			}
		}
		makeRepair := func(automatic bool) *agentRepair {
			t.Helper()
			id := seedFailureIncident(t, f, project, service, env, "DIAGNOSING")
			key, target := "logs/"+id+".log", uuid.NewString()
			body := object{"pipeline": object{"projectId": project, "serviceId": service, "environmentId": env, "definition": object{"buildLocation": "TARGET"}}, "targets": targets}
			f.put(t, "update tasks set payload_json=?,log_file_key=? where id=?", encode(body), key, id)
			f.put(t, "insert into task_targets(id,task_id,server_id,server_name_snapshot,host_snapshot,status) values(?,?,?,'original','fixture.invalid','FAILED')", target, id, host)
			f.put(t, "update task_steps set task_target_id=?,execution_target_key=? where task_id=?", target, host, id)
			if _, err := tasklog.Append(taskLogDir(), key, "", []byte("private-log: npm: command not found")); err != nil {
				t.Fatal(err)
			}
			q := api.recoveryRequest(t.Context())
			var repair *agentRepair
			_, err := q.jobTransaction(func() (any, error) {
				candidate, err := q.repairCandidate(id, uuid.NewString(), "DIAGNOSING")
				if err != nil {
					return nil, err
				}
				if candidate == nil || candidate.automatic != automatic || candidate.tool != "npm" {
					t.Fatalf("unexpected repair candidate %+v", candidate)
				}
				repair = candidate
				claim := &diagnosisClaim{id: id, revision: "revision", at: 1, findings: diagnoseFailure("FAILED", "npm: command not found", true)}
				return nil, candidate.propose(q, claim, "缺少 npm")
			})
			if err != nil {
				t.Fatal(err)
			}
			return repair
		}
		manual := makeRepair(false)
		path := "proposals/" + manual.proposal + "/confirm"
		f.put(t, "update servers set automatic_execution_credential_nonce=null where id=?", host)
		f.post(t, path, object{}, 409)
		f.put(t, "update servers set automatic_execution_credential_nonce='private-nonce' where id=?", host)
		f.put(t, "update credentials set nonce='rotated'")
		f.post(t, path, object{}, 409)
		f.put(t, "update credentials set nonce='private-nonce'")
		f.put(t, "update ai_action_proposals set preview_json='{}' where id=?", manual.proposal)
		f.post(t, path, object{}, 409)
		f.put(t, "update ai_action_proposals set preview_json=? where id=?", encode(manual.preview), manual.proposal)
		reply := f.post(t, path, object{}, 201)
		task := field(obj(reply["task"]), "id")
		if task == "" || strings.Contains(encode(reply), "private-") || at(f.post(t, path, object{}, 201), "task", "id") != task {
			t.Fatal("approval must return one sanitized task receipt")
		}
		var calls atomic.Int32
		queue := taskworker.NewQueue(api.Database)
		queue.CheckAgentRepair = api.CheckAgentRepair
		worker := taskworker.NewHost(queue, func(ctx context.Context, tgt taskworker.Target, cmd string, emit func([]byte) error, guard func(context.Context) error) taskworker.Result {
			if err := guard(ctx); err != nil || tgt.ID != host {
				t.Errorf("guard %v", err)
				return taskworker.Result{Status: "FAILED"}
			}
			index := int(calls.Add(1)) - 1
			if index >= len(manual.steps) || cmd != at(manual.steps[index], "command") {
				t.Error("unexpected command")
			}
			exit := 0
			return taskworker.Result{Status: "SUCCESS", Exit: &exit}
		}, taskLogDir(), 1)
		run := func(source, want string) {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- worker.Run(ctx) }()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			sweep := api.AgentFailureSweep(func(context.Context, *sql.Tx) error { return nil })
			var status string
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
				if err := sweep(ctx, now()); err != nil {
					t.Fatal(err)
				}
				if err := f.q.row("select status from ai_failure_incidents where task_id=?", source).Scan(&status); err != nil {
					t.Fatal(err)
				}
				if status == want {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Fatalf("got %s want %s", status, want)
		}
		run(manual.source, "VERIFIED")
		if int(calls.Load()) != len(manual.steps) {
			t.Fatal(calls.Load())
		}
		// Even with a successful postcheck, a substituted intermediate receipt
		// must send the incident to manual review after restart.
		f.put(t, "update task_steps set step_key='substituted' where task_id=? and step_order=2", task)
		f.put(t, "update ai_failure_incidents set status='REPAIRING' where task_id=?", manual.source)
		if err := api.AgentFailureSweep(func(context.Context, *sql.Tx) error { return nil })(t.Context(), now()); err != nil {
			t.Fatal(err)
		}
		var state string
		if err := f.q.row("select status from ai_failure_incidents where task_id=?", manual.source).Scan(&state); err != nil || state != "MANUAL" {
			t.Fatal(state, err)
		}
		setPolicy(object{"mode": "FULL_CONTROL", "serverIds": []string{host}, "requireConfirmActions": []string{"initialize_component"}})
		waiting := makeRepair(false)
		f.post(t, "proposals/"+waiting.proposal+"/reject", object{}, 201)
		setPolicy(object{"mode": "FULL_CONTROL", "serverIds": []string{host}})
		auto := makeRepair(true)
		setPolicy(object{"mode": "CONFIRM"})
		worker = taskworker.NewHost(queue, func(context.Context, taskworker.Target, string, func([]byte) error, func(context.Context) error) taskworker.Result {
			t.Error("dispatched revoked automatic repair")
			return taskworker.Result{Status: "FAILED"}
		}, taskLogDir(), 1)
		run(auto.source, "MANUAL")
		var count int
		if err := f.q.row("select count(*) from tasks where idempotency_key like 'ai-repair:%'").Scan(&count); err != nil || count != 2 {
			t.Fatal(count, err)
		}
	})
}

func TestAgentRepairProbe(t *testing.T) {
	r := agentRepair{component: "node", tool: "npm"}
	base := "os=ubuntu\nuid=0\napt-get=available\nprobeComplete=1\n"
	if !r.verifiedFacts(agentHostFacts(base)) {
		t.Fatal("missing npm")
	}
	for _, v := range []string{"", "uid=0\nprobeComplete=1\n", base + "packageActivity=busy\n", base + "npm=available\n", strings.Replace(base, "uid=0", "uid=1", 1)} {
		if r.verifiedFacts(agentHostFacts(v)) {
			t.Fatal("accepted ambiguous inspection")
		}
	}
}
