package bootstrap

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStandaloneHandoff(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	t.Setenv("DATABASE_CLIENT", "sqlite")
	t.Setenv("DATABASE_PATH", filepath.Join(t.TempDir(), "app.db"))
	t.Setenv("WORKER_ENABLED", "true")
	t.Setenv("TASK_EXECUTOR", "go")
	t.Setenv("ENCRYPTION_KEY", "invalid") // Detection runs before initialization.
	if err := Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := CheckStandalone(ctx); err != nil {
		t.Fatal(err)
	}
	db, err := database(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.ExecContext(ctx, `insert into users(id,username,password_hash,created_at,updated_at) values('owner','owner','unused',0,0);
 insert into tasks(id,task_type,created_by,payload_json,created_at,updated_at) values('old','PIPELINE','owner','{"token":"PRIVATE"}',0,0)`); err != nil {
		t.Fatal(err)
	}
	for _, check := range []func(context.Context) error{CheckStandalone, ServeStandalone} {
		if err := check(ctx); err == nil || !strings.Contains(err.Error(), "PIPELINE") || strings.Contains(err.Error(), "PRIVATE") {
			t.Fatalf("handoff check: %v", err)
		}
	}
	var status string
	var owners int
	if err = db.QueryRowContext(ctx, `select status,(select count(*) from system_settings where key='worker:sqlite-owner') from tasks where id='old'`).Scan(&status, &owners); err != nil || status != "PENDING" || owners != 0 {
		t.Fatalf("preflight changed queue: %s %d %v", status, owners, err)
	}
	if _, err = db.ExecContext(ctx, "update tasks set status='CANCELLED' where id='old'"); err != nil {
		t.Fatal(err)
	}
	if err := CheckStandalone(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err = db.ExecContext(ctx, `insert into projects(id,name,slug,created_by,created_at,updated_at) values('p','p','p','owner',0,0);
    insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g','p',1,'{}',0,0);
    insert into execution_graph_triggers(id,project_id,flow_id,version,name,kind,config_json,enabled,created_by,created_at,updated_at) values('legacy-rule','p','start',1,'api','API','{}',1,'owner',0,0);
    insert into execution_graph_trigger_events(id,trigger_id,event_key,request_hash,status,created_at) values('legacy-event','legacy-rule','first','hash','PENDING',0)`); err != nil {
		t.Fatal(err)
	}
	if err = CheckStandalone(ctx); err == nil || !strings.Contains(err.Error(), "legacy-rule") || !strings.Contains(err.Error(), "legacy-event") {
		t.Fatal("missing trigger handoff diagnostic", err)
	}
	if err = ServeStandalone(ctx); err == nil || !strings.Contains(err.Error(), "legacy-event") {
		t.Fatal("started before checking outstanding trigger events", err)
	}
}
