package control

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/Yui100901/veyops/internal/tasklog"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestRunRetentionRules(t *testing.T) {
	r := retentionRule{Mode: "DAYS", Value: 3}
	d := int64(3) * (24 * time.Hour).Milliseconds()
	if !r.due(100, d+100, 1, false) || r.due(101, d+100, 1, false) || r.due(100, d+100, 1, true) {
		t.Fatal("wrong day boundary")
	}
	cfg := retentionSettings{Defaults: retentionPair{History: r, Logs: r}, Projects: map[string]retentionPair{"p": {History: retentionRule{Mode: "INHERIT"}, Logs: retentionRule{Mode: "DISABLED"}}}}
	if p := cfg.effective("p"); p.History != r || p.Logs.due(1, d+100, 4, false) {
		t.Fatal(p)
	}
}

func TestRunRetentionAPI(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newRuleFixture(t, driver, location)
		a := f.q.api
		router := chi.NewRouter()
		a.Register(router, map[string]bool{"settings": true, "task-logs": true, "execution-graphs": true}, "test")
		f.router = router
		dir := t.TempDir()
		t.Setenv("DATA_DIR", dir)
		const path = "run-retention"
		call := func(method, tail string, body object, want int) object {
			t.Helper()
			return ruleResponse(t, f.call(t, method, path+tail, body, nil), want)
		}
		owner := func(context.Context, *sql.Tx) error { return nil }
		sweep := func() {
			t.Helper()
			if err := a.RunRetentionSweep(owner)(t.Context(), now()); err != nil {
				t.Fatal(err)
			}
		}
		cfg := call("GET", "", nil, 200)
		if at(cfg, "settings", "automatic") != false || at(cfg, "settings", "defaults", "logs", "mode") != "DISABLED" {
			t.Fatal(cfg)
		}
		f.put(t, "update users set role='OPERATOR'")
		call("GET", "", nil, 403)
		call("POST", "/execute", object{}, 403)
		f.put(t, "update users set role='ADMIN'")
		call("POST", "/preview", object{"revision": "", "settings": object{"defaults": object{"logs": object{"mode": "LAST", "value": 0}}}}, 400)

		add := func(status string, stamp int64) (string, string, string) {
			t.Helper()
			run, task := uuid.NewString(), uuid.NewString()
			key := "logs/1970/01/" + task + ".log"
			f.put(t, "insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,finished_at,execution_server_id) values(?,?,?,1,'start','build','u',?,'h','h','{}',?,0,?,?)", run, f.project, f.project, run, status, stamp, f.server)
			f.put(t, "insert into tasks(id,project_id,name,task_type,status,created_by,payload_json,created_at,updated_at,finished_at,log_size_bytes,log_file_key) values(?,?,'logs','GRAPH_MODULE',?,'u','{}',0,0,?,5,?)", task, f.project, status, stamp, key)
			f.put(t, "insert into execution_node_runs(id,run_id,node_id,node_type,name,position,status,task_id,log) values(?,?,'step','BUILD','compile',0,?,?,'摘要')", uuid.NewString(), run, status, task)
			if _, err := tasklog.Append(dir, key, "", []byte("build")); err != nil {
				t.Fatal(err)
			}
			if _, err := tasklog.Append(dir, key, f.server, []byte("build")); err != nil {
				t.Fatal(err)
			}
			return run, task, filepath.Join(dir, key)
		}
		old, task, oldFile := add("SUCCESS", 1)
		fail, _, failFile := add("FAILED", 2)
		active, _, _ := add("RUNNING", 3)
		latest, _, _ := add("SUCCESS", 4)
		second, _, _ := add("SUCCESS", 5)
		again, _, _ := add("SUCCESS", 6)
		batch := uuid.NewString()
		f.put(t, "insert into release_batches(id,project_id,inputs_json,created_at) values(?,?,'{}',0)", batch, f.project)
		f.put(t, "insert into release_batch_members(run_id,batch_id,server_id,attempt) values(?,?,?,1),(?,?,?,1),(?,?,?,2)", latest, batch, f.server, second, batch, uuid.NewString(), again, batch, f.server)
		sweep()
		f.count(t, "execution_flow_runs where deleted_at is not null", 0)
		settings := obj(cfg["settings"])
		settings["automatic"] = true
		defaults := obj(settings["defaults"])
		defaults["logs"] = object{"mode": "LAST", "value": 1}
		payload := object{"revision": "", "settings": settings}
		preview := func() object {
			t.Helper()
			delete(payload, "previewHash")
			return call("POST", "/preview", payload, 200)
		}
		save := func() object {
			t.Helper()
			p := preview()
			payload["previewHash"] = p["previewHash"]
			res := call("PUT", "", payload, 200)
			payload["revision"] = res["revision"]
			return p
		}
		execute := func(p object, want int) object {
			t.Helper()
			return call("POST", "/execute", object{"revision": payload["revision"], "previewHash": p["previewHash"]}, want)
		}
		p := save()
		if p["logs"] != float64(1) || p["history"] != float64(0) || p["estimatedBytes"] != float64(5) {
			t.Fatal(p)
		}
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", runledger.TargetPrefix+"pilot", encode(runledger.State{Applied: old, Verified: old}))
		execute(p, 409)
		if fresh := preview(); fresh["logs"] != float64(0) {
			t.Fatal(fresh)
		}
		ruleResponse(t, f.call(t, "DELETE", "projects/"+f.project+"/execution-graph/runs/"+old, nil, nil), 409)
		f.put(t, "delete from system_settings where key=?", runledger.TargetPrefix+"pilot")
		testRetentionSources(t, f, old, latest, active, preview)
		key := "logs/1970/01/" + task + ".log"
		f.put(t, "insert into tasks(id,name,task_type,status,created_by,payload_json,created_at,updated_at,finished_at,log_file_key) values('shared','other','COMMAND','SUCCESS','u','{}',0,0,1,?)", key)
		if fresh := preview(); fresh["logs"] != float64(0) {
			t.Fatal(fresh)
		}
		f.put(t, "delete from tasks where id='shared'")
		if err := os.WriteFile(oldFile+".image.tar.gz", []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		blocker := oldFile + ".targets/other"
		if err := os.WriteFile(blocker, []byte("unsafe"), 0600); err != nil {
			t.Fatal(err)
		}
		if got := execute(preview(), 200); got["deferred"] != float64(1) {
			t.Fatal(got)
		}
		if _, err := os.Stat(oldFile); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(blocker); err != nil {
			t.Fatal(err)
		}
		// Simulate a crash after unlink and before the completion marker.
		if err := os.Remove(oldFile); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				if err := a.RunRetentionSweep(owner)(t.Context(), now()); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		sweep()
		if _, err := os.Stat(oldFile + ".targets"); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		for _, file := range []string{oldFile + ".image.tar.gz", failFile} {
			if _, err := os.Stat(file); err != nil {
				t.Fatal(err)
			}
		}
		f.count(t, "audit_logs where action='task.log.retire'", 1)
		read := ruleResponse(t, f.call(t, "GET", "projects/"+f.project+"/execution-graph/runs/"+old+"/nodes/step/logs", nil, nil), 200)
		if read["cleaned"] != true || !strings.Contains(field(read, "content"), "清理") || read["summary"] != "摘要" {
			t.Fatal(read)
		}
		defaults["history"] = object{"mode": "LAST", "value": 1}
		p = save()
		if p["groups"] != float64(1) || p["history"] != float64(1) {
			t.Fatal(p)
		}
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", flowSubscriptionPrefix+"u", encode([]flowSubscription{{Project: f.project, Mode: "ALL", Since: 1}}))
		execute(p, 409)
		if fresh := preview(); at(fresh, "skipped", "站内通知待汇总") != float64(1) {
			t.Fatal(fresh)
		}
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,'{}',0)", flowNoticeDone+old)
		if fresh := preview(); fresh["history"] != float64(1) {
			t.Fatal(fresh)
		}
		f.put(t, "update execution_flow_runs set inputs_json=? where id=?", encode(object{"trigger": object{"upstreamRunId": old}}), active)
		execute(p, 409)
		f.put(t, "update execution_flow_runs set inputs_json='{}' where id=?", active)
		f.put(t, "update execution_flow_runs set workspace_path='still retained' where id=?", old)
		execute(p, 409)
		f.put(t, "update execution_flow_runs set workspace_cleaned_at=2 where id=?", old)
		execute(preview(), 200)
		sweep()
		f.count(t, "execution_flow_runs where deleted_at is not null", 1)
		f.count(t, "execution_flow_runs where id=? and deleted_at is null", 1, fail)
		f.count(t, "tasks where deleted_at is not null", 1)
		f.count(t, "system_settings where key=?", 1, tasklog.RetentionOwner+task)
		f.count(t, "audit_logs where action='execution-flow.retire'", 1)
		if err := a.RunRetentionSweep(func(context.Context, *sql.Tx) error { return sql.ErrTxDone })(t.Context(), now()); !errors.Is(err, sql.ErrTxDone) {
			t.Fatal("missing lease guard", err)
		}
	})
}

func testRetentionSources(t *testing.T, f *ruleFixture, old, latest, active string, preview func() object) {
	t.Helper()
	artifact, service := uuid.NewString(), uuid.NewString()
	f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'svc','svc',0,0)", service, f.project)
	f.put(t, "insert into artifacts(id,graph_run_id,project_id,service_id,artifact_type,storage_type,storage_key,created_at,pinned_at) values(?,?,?,?,'FILE','LOCAL_FILE','pilot',0,1)", artifact, old, f.project, service)
	if p := preview(); at(p, "skipped", "已固定产物") != float64(1) {
		t.Fatal(p)
	}
	f.put(t, "update artifacts set pinned_at=null where id=?", artifact)
	assertProtected := func() {
		t.Helper()
		ids, err := f.q.deploymentAndTaskArtifacts()
		if err != nil || !ids[artifact] {
			t.Fatal(ids, err)
		}
		if p := preview(); p["logs"] != float64(0) {
			t.Fatal(p)
		}
	}
	f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", releaseRequestPrefix+"pilot", encode(approvalView{Status: "PENDING", ArtifactIDs: []string{artifact}, ExpiresAt: now() + 60000}))
	assertProtected()
	f.put(t, "delete from system_settings where key=?", releaseRequestPrefix+"pilot")
	inputs := encode(object{"simplified": object{"artifactInputs": []object{{"sourceRunId": old, "artifactId": artifact}}}})
	f.put(t, "update execution_flow_runs set inputs_json=? where id=?", inputs, active)
	assertProtected()
	f.put(t, "update execution_flow_runs set inputs_json='{}' where id=?", active)
	f.put(t, "update execution_flow_runs set inputs_json=? where id=?", inputs, latest)
	newest := uuid.NewString()
	f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0),(?,?,0)", runledger.TargetPrefix+"pilot", encode(runledger.State{Applied: newest, Verified: newest}), runledger.ResultPrefix+newest, encode(runledger.Result{PreviousVerified: latest}))
	assertProtected()
	f.put(t, "delete from system_settings where key in (?,?)", runledger.TargetPrefix+"pilot", runledger.ResultPrefix+newest)
	f.put(t, "update execution_flow_runs set inputs_json='{}' where id=?", latest)
	if ids, err := f.q.deploymentAndTaskArtifacts(); err != nil || ids[artifact] {
		t.Fatal(ids, err)
	}
	f.put(t, "delete from artifacts where id=?", artifact)
}
