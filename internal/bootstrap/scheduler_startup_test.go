package bootstrap

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSchedulerStartupAndShadow(t *testing.T) {
	const timeout = 20 * time.Second
	addr, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := addr.Addr().String()
	_, port, _ := net.SplitHostPort(endpoint)
	addr.Close()
	t.Setenv("PORT", port)
	t.Setenv("HOST", "127.0.0.1")
	t.Setenv("TS_UPSTREAM", "http://127.0.0.1:1")
	t.Setenv("DATABASE_CLIENT", "sqlite")
	t.Setenv("DATABASE_PATH", filepath.Join(t.TempDir(), "app.db"))
	t.Setenv("GO_READ_ROUTES", "")
	t.Setenv("ENCRYPTION_KEY", strings.Repeat("ab", 32))
	t.Setenv("WORKER_ENABLED", "true")
	setup, cancelSetup := context.WithTimeout(t.Context(), timeout)
	defer cancelSetup()
	db, err := database(setup, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(setup); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ module, table, executor string }{
		{"address-sampling", "address_probes", "go"},
		{"address-sampling", "address_probes", "ts"},
		{"inspection-history", "configuration_baselines", "go"},
		{"inspection-history", "configuration_baselines", "ts"},
		{"monitor-sampling", "monitor_hosts", "go"},
		{"runtime-discovery", "service_runtime_discovery", "go"},
		{"service-sampling", "service_monitor_deferred", "go"},
		{"service-sampling", "service_monitor_deferred", "ts"},
		{"service-log-collector", "service_log_streams", "go"},
		{"service-protection-scheduler", "service_protection_configs", "go"},
		{"service-protection-scheduler", "service_protection_configs", "ts"},
	} {
		t.Run(tc.module+"-"+tc.executor, func(t *testing.T) {
			// Each startup probe owns its deadline. SQLite schema changes under
			// the race detector can otherwise consume later probes' time.
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			t.Setenv("GO_CONTROL_MODULES", tc.module)
			t.Setenv("TASK_EXECUTOR", tc.executor)
			if _, err := db.ExecContext(ctx, "alter table "+tc.table+" rename to unavailable_scheduler_table"); err != nil {
				t.Fatal(err)
			}
			defer func() {
				restore, stop := context.WithTimeout(t.Context(), timeout)
				defer stop()
				if _, err := db.ExecContext(restore, "alter table unavailable_scheduler_table rename to "+tc.table); err != nil {
					t.Error(err)
				}
			}()
			if err := Serve(ctx); err == nil || !strings.Contains(err.Error(), "initialize "+tc.module) {
				t.Fatalf("expected startup to fail for %s: %v", tc.module, err)
			}
		})
	}
	// In a read-only shadow neither the embedded consumer nor the independent
	// protection scheduler may touch their ledgers, even when both are configured.
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	t.Setenv("TASK_EXECUTOR", "go")
	t.Setenv("WORKER_ENABLED", "false")
	t.Setenv("GO_CONTROL_MODULES", "address-sampling,inspection-history,operation-schedules,service-protection-scheduler")
	if _, err := db.ExecContext(ctx, "alter table service_protection_configs rename to offline_configs"); err != nil {
		t.Fatal(err)
	}
	shadow, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- Serve(shadow) }()
	client := http.Client{Timeout: time.Second}
	for {
		resp, err := client.Get("http://" + endpoint + prefix + "health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("shadow health status %d", resp.StatusCode)
			}
			break
		}
		select {
		case err := <-done:
			t.Fatalf("shadow exited: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	var owners int
	if err := db.QueryRowContext(ctx, "select count(*) from system_settings where key='worker:sqlite-owner'").Scan(&owners); err != nil || owners != 0 {
		t.Fatalf("shadow acquired worker ownership: %d (%v)", owners, err)
	}
	stop()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
