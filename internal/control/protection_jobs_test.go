package control

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/store"
)

const scanExit = 79

// Exit immediately after the scan commits, without closing the database pool.
func TestProtectionScanChild(t *testing.T) {
	location := os.Getenv("VEYOPS_TEST_PROTECTION_DB")
	if location == "" {
		t.Skip("scheduler process fixture")
	}
	at, err := strconv.ParseInt(os.Getenv("VEYOPS_TEST_PROTECTION_AT"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), os.Getenv("VEYOPS_TEST_PROTECTION_DRIVER"), location, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = New(db, false).AdvanceProtection(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	os.Exit(scanExit)
}

func protectionScanProcess(ctx context.Context, driver, location string, at int64) error {
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProtectionScanChild$")
	child.Env = append(os.Environ(), "VEYOPS_TEST_PROTECTION_DRIVER="+driver, "VEYOPS_TEST_PROTECTION_DB="+location, "VEYOPS_TEST_PROTECTION_AT="+strconv.FormatInt(at, 10))
	output, err := child.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == scanExit {
		return nil
	}
	return fmt.Errorf("scheduler did not reach commit checkpoint (%v): %s", err, output)
}

func TestProtectionScheduleRestart(t *testing.T) {
	controlDatabases(t, protectionRestart)
}

func protectionRestart(t *testing.T, driver, location string) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	db, err := store.Open(ctx, driver, location, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	q := &request{api: New(db, false), Request: httptest.NewRequestWithContext(ctx, "GET", "/", nil)}
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	scan := func(query string, dest ...any) {
		t.Helper()
		if err := q.row(query).Scan(dest...); err != nil {
			t.Fatal(err)
		}
	}
	day := int64(24 * time.Hour / time.Millisecond)
	due := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	retry := due + 60_000
	put("insert into users(id,username,password_hash,created_at,updated_at) values('owner','operator','fixture',0,0)")
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values('p','p','p','owner',0,0)")
	put("insert into services(id,project_id,name,slug,created_at,updated_at) values('s','p','s','s',0,0)")
	put("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values('ssh','ssh','SSH_PASSWORD','fixture','fixture','fixture','owner',0,0)")
	target := func(host string) object {
		put("insert into servers(id,name,host,port,username,credential_id,created_at,updated_at) values(?,?,?,22,'ops','ssh',0,0)", host, host, host)
		return object{"id": host, "name": host, "host": host, "port": 22, "username": "ops", "credentialId": "ssh", "credentialNonce": "fixture", "hostKeyFingerprint": "fixture"}
	}
	vault := object{"target": target("vault")}
	config := object{"source": object{"target": target("source")}, "storage": vault, "cron": "*/5 * * * *", "timeZone": "UTC", "retentionDays": 1}
	put("insert into service_protection_configs(service_id,project_id,config_json,owner_id,next_at,revision,cleanup_at,updated_at) values('s','p',?,'owner',?,1,?,0)", encode(config), due, due-day)
	if err = q.api.AdvanceProtection(ctx, due-day); err != nil {
		t.Fatal(err)
	}
	var jobs int
	var next, cleanup int64
	readCursors := func() {
		scan("select next_at,cleanup_at from service_protection_configs where service_id='s'", &next, &cleanup)
	}
	readCursors()
	scan("select count(*) from service_protection_jobs", &jobs)
	if jobs != 0 || next != due || cleanup != due {
		t.Fatalf("empty retention scan: jobs=%d cursors=(%d,%d)", jobs, next, cleanup)
	}
	task := func(id, status string) {
		put("insert into tasks(id,task_type,status,created_by,project_id,service_id,payload_json,created_at,updated_at) values(?,'SERVICE_PROTECTION',?,'owner','p','s','{}',0,0)", id, status)
	}
	copyAt := func(id string, created int64) {
		task(id, "SUCCESS")
		put("insert into service_protection_copies(id,service_id,task_id,created_at,source_server_id,source_database,storage_server_id,physical_json,vault_json,pinned,status) values(?,'s',?,?,'source','orders','vault','{}',?,0,'AVAILABLE')", id, id, created, encode(vault))
	}
	copyAt("expired", retry-day)
	copyAt("still-fresh", retry-day+1)
	copyAt("verifying", due-day)
	copyAt("latest", due)
	copyAt("older", due-day-1)
	task("verify-task", "RUNNING")
	put("insert into service_protection_jobs(task_id,service_id,kind,copy_id,snapshot_json,created_at) values('verify-task','s','VERIFY','verifying','{}',0)")

	// Fail after submitting a task but before its transaction can commit. Both
	// kinds must roll back their task ledgers and defer their unchanged occurrence.
	put("alter table audit_logs rename to unavailable_audits")
	if err = q.api.AdvanceProtection(ctx, due); err == nil {
		t.Fatal("expected queue audit to fail")
	}
	var tasks int
	scan("select count(*) from tasks where status='PENDING'", &tasks)
	scan("select count(*) from service_protection_jobs where kind in ('BACKUP','CLEANUP')", &jobs)
	readCursors()
	if tasks != 0 || jobs != 0 || next != retry || cleanup != retry {
		t.Fatalf("failed scan left tasks=%d jobs=%d cursors=(%d,%d)", tasks, jobs, next, cleanup)
	}
	put("alter table unavailable_audits rename to audit_logs")
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- protectionScanProcess(ctx, driver, location, retry) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		return
	}
	var raw string
	scan("select snapshot_json from service_protection_jobs where kind='CLEANUP'", &raw)
	snapshot, err := parseObject(raw)
	if err != nil || encode(snapshot["cleanupIds"]) != `["older","expired"]` {
		t.Fatalf("retention candidates at retry boundary: %s (%v)", raw, err)
	}
	// A completed task cannot mask a replay via active-job deduplication.
	put("update tasks set status='SUCCESS' where status='PENDING'")
	if err = protectionScanProcess(ctx, driver, location, retry); err != nil {
		t.Fatal(err)
	}
	readCursors()
	scan("select count(*) from service_protection_jobs where kind='BACKUP'", &jobs)
	scan("select count(*) from service_protection_jobs where kind='CLEANUP'", &tasks)
	if jobs != 1 || tasks != 1 || next != due+300_000 || cleanup != retry+day {
		t.Fatalf("after restart backups=%d cleanups=%d cursors=(%d,%d)", jobs, tasks, next, cleanup)
	}
}
