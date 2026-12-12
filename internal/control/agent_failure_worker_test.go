package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestAgentFailureSweep(t *testing.T) {
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "false")
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		project, service, env := seedFailureSettings(t, f)
		a := f.q.api
		sweep := a.AgentFailureSweep(func(context.Context, *sql.Tx) error { return nil })
		check := func(id, status string) {
			t.Helper()
			var stored string
			if err := f.q.row("select status from ai_failure_incidents where task_id=?", id).Scan(&stored); err != nil || stored != status {
				t.Fatal(stored, status, err)
			}
		}
		pending := seedFailureIncident(t, f, project, service, env, "PENDING")
		expired := seedFailureIncident(t, f, project, service, env, "AWAITING_APPROVAL")
		stale := seedFailureIncident(t, f, project, service, env, "DIAGNOSING")
		expiredID := uuid.NewString()
		f.put(t, "insert into ai_action_proposals(id,created_by,action_type,payload_json,preview_json,risk_level,expires_at,created_at) values(?,'u','initialize_component','{}','{}','HIGH',1,1)", expiredID)
		f.put(t, "update ai_failure_incidents set proposal_id=? where task_id=?", expiredID, expired)
		repair := func(success bool) string {
			id := seedFailureIncident(t, f, project, service, env, "REPAIRING")
			task, approval := uuid.NewString(), uuid.NewString()
			body := object{"aiRepair": object{"taskId": id, "proposalId": approval}}
			f.put(t, "insert into tasks(id,task_type,status,project_id,service_id,environment_id,created_by,payload_json,idempotency_key,created_at,updated_at) values(?,'OPERATION_PLAN','SUCCESS',?,?,?,'u',?,?,1,1)", task, project, service, env, encode(body), "ai-repair:"+id)
			f.put(t, "insert into ai_action_proposals(id,created_by,action_type,status,payload_json,preview_json,risk_level,expires_at,task_id,created_at) values(?,'u','initialize_component','APPROVED','{}','{}','HIGH',1,?,1)", approval, task)
			f.put(t, "update ai_failure_incidents set proposal_id=?,repair_task_id=? where task_id=?", approval, task, id)
			if success {
				f.put(t, "insert into task_steps(id,task_id,execution_target_key,step_key,step_order,step_type,status,exit_code) values(?,?,'server','postcheck-1',1,'COMMAND','SUCCESS',0)", uuid.NewString(), task)
			}
			return id
		}
		done, incomplete := repair(true), repair(false)
		lost := errors.New("lost")
		if err := a.AgentFailureSweep(func(context.Context, *sql.Tx) error { return lost })(t.Context(), now()); !errors.Is(err, lost) {
			t.Fatal(err)
		}
		check(pending, "PENDING")
		check(expired, "AWAITING_APPROVAL")
		for range 2 {
			if err := sweep(t.Context(), now()); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []string{pending, expired, stale, incomplete} {
			check(id, "MANUAL")
		}
		check(done, "VERIFIED")
		for _, query := range []string{
			"select count(*) from ai_action_proposals where status='EXPIRED'",
			"select count(*) from ai_failure_incidents where findings_json like '%MISSING_TOOL%'",
			"select count(*) from audit_logs where action='ai.failure.diagnosing'",
		} {
			var n int
			if err := f.q.row(query).Scan(&n); err != nil || n != 1 {
				t.Fatal(query, n, err)
			}
		}
	})
}

func seedFailureSettings(t *testing.T, f *chatFixture) (string, string, string) {
	t.Helper()
	project, service, env := uuid.NewString(), uuid.NewString(), uuid.NewString()
	f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'test','test','u',1,1)", project)
	f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'svc','svc',0,0)", service, project)
	f.put(t, "insert into environments(id,project_id,name,slug,created_at,updated_at) values(?,?,'env','env',0,0)", env, project)
	f.put(t, "insert into ai_failure_settings(service_id,environment_id,enabled,revision) values(?,?,1,'revision')", service, env)
	return project, service, env
}

func seedFailureIncident(t *testing.T, f *chatFixture, project, service, env, status string) string {
	t.Helper()
	id := uuid.NewString()
	body := object{"pipeline": object{"projectId": project, "serviceId": service, "environmentId": env}, "targets": []sshTarget{{ID: "private-server", Nonce: "private-nonce"}}}
	f.put(t, "insert into tasks(id,task_type,status,project_id,service_id,environment_id,created_by,payload_json,created_at,updated_at) values(?,'PIPELINE','FAILED',?,?,?,'u',?,1,1)", id, project, service, env, encode(body))
	f.put(t, "insert into task_steps(id,task_id,execution_target_key,step_key,step_order,step_type,status,exit_code) values(?,?,'private-server','node:private-node',1,'BUILD','FAILED',127)", uuid.NewString(), id)
	f.put(t, "insert into ai_failure_incidents(task_id,service_id,environment_id,revision,status,summary,created_at,updated_at) values(?,?,?,'revision',?,'pending',1,1)", id, service, env, status)
	return id
}

func TestAgentFailureModel(t *testing.T) {
	entry := os.Getenv("VEYOPS_TEST_AGENT_ENTRY")
	if entry == "" {
		t.Skip("set VEYOPS_TEST_AGENT_ENTRY to the compiled optional Agent")
	}
	t.Setenv("VEYOPS_AI_AGENT_ENABLED", "true")
	t.Setenv("VEYOPS_AI_AGENT_ENTRY", entry)
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		project, service, env := seedFailureSettings(t, f)
		first := seedFailureIncident(t, f, project, service, env, "PENDING")
		var count atomic.Int32
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), "private-") || strings.Contains(string(b), project) || strings.Contains(string(b), "agent-key-test") || !strings.Contains(string(b), "MISSING_TOOL") || !strings.Contains(string(b), "127") {
				t.Error("unexpected failure evidence")
			}
			if count.Add(1) == 2 {
				if _, err := f.q.api.Database.Exec("update users set role='VIEWER' where id='u'"); err != nil {
					t.Error(err)
				}
			}
			content := encode(object{"summary": "缺少构建程序，请核查。", "failedPhase": "BUILD"})
			_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": object{"content": content}}}})
		}))
		defer model.Close()
		f.post(t, "providers", object{"name": "provider", "model": "fixture", "baseUrl": model.URL + "/v1", "apiKey": "agent-key-test", "enabled": true, "timeoutSeconds": 10}, 201)
		sweep := f.q.api.AgentFailureSweep(func(context.Context, *sql.Tx) error { return nil })
		done := make(chan error, 3)
		for range 3 {
			go func() { done <- sweep(t.Context(), now()) }()
		}
		for range 3 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		second := seedFailureIncident(t, f, project, service, env, "PENDING")
		if err := sweep(t.Context(), now()); err != nil {
			t.Fatal(err)
		}
		if count.Load() != 2 {
			t.Fatalf("%d model calls", count.Load())
		}
		for id, want := range map[string]string{first: "ADVICE", second: "MANUAL"} {
			var stored, summary string
			if err := f.q.row("select status,summary from ai_failure_incidents where task_id=?", id).Scan(&stored, &summary); err != nil || stored != want || strings.Contains(summary, "缺少构建程序") != (id == first) {
				t.Fatal(stored, want, summary, err)
			}
		}
	})
}
