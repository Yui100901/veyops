package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/Yui100901/veyops/internal/control"
	"github.com/Yui100901/veyops/internal/depcache"
	"github.com/Yui100901/veyops/internal/graphadvance"
	product "github.com/Yui100901/veyops/internal/modules"
	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/go-chi/chi/v5"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
func database(ctx context.Context, ro bool) (*store.Store, error) {
	driver := env("DATABASE_CLIENT", "sqlite")
	location := env("DATABASE_PATH", "data/database/app.db")
	if driver == "postgres" {
		location = os.Getenv("DATABASE_URL")
		if location == "" {
			return nil, errors.New("DATABASE_URL required for postgres")
		}
	}
	if driver == "sqlite" && !ro {
		if err := os.MkdirAll(filepath.Dir(location), 0700); err != nil {
			return nil, err
		}
	}
	return store.Open(ctx, driver, location, ro)
}
func Migrate(ctx context.Context) error {
	db, e := database(ctx, false)
	if e != nil {
		return e
	}
	defer db.Close()
	return db.Migrate(ctx)
}
func Serve(ctx context.Context) error { return serve(ctx, false) }

// ServeStandalone starts the native HTTP host and its embedded worker without a Nest origin.
func ServeStandalone(ctx context.Context) error { return serve(ctx, true) }

func serve(ctx context.Context, standalone bool) error {
	port := env("PORT", "3000")
	n, e := strconv.Atoi(port)
	if e != nil || n < 1 || n > 65535 {
		return errors.New("invalid PORT")
	}
	if zone := os.Getenv("TZ"); zone != "" {
		if _, e := time.LoadLocation(zone); e != nil {
			return errors.New("invalid TZ")
		}
	}
	address := net.JoinHostPort(env("HOST", "127.0.0.1"), port)
	var target *url.URL
	if !standalone {
		target, e = url.Parse(env("TS_UPSTREAM", "http://127.0.0.1:3001"))
		if e != nil || target.Host == "" || target.User != nil || target.RawQuery != "" || target.Fragment != "" || (target.Path != "" && target.Path != "/") || (target.Scheme != "http" && target.Scheme != "https") {
			return errors.New("TS_UPSTREAM must be an HTTP(S) origin")
		}
		if target.Host == address || target.Port() == port && (target.Hostname() == "localhost" || target.Hostname() == "127.0.0.1" || target.Hostname() == "::1") {
			return errors.New("TS_UPSTREAM points to the Go listener")
		}
	}
	enabled := map[string]bool{}
	var plan *product.Plan
	if standalone {
		plan, e = product.LoadPlan()
		if e != nil {
			return e
		}
		for name := range routes {
			enabled[name] = plan.Potential().Route("GET", prefix+name)
		}
	} else {
		for _, v := range strings.Split(os.Getenv("GO_READ_ROUTES"), ",") {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if _, ok := routes[v]; !ok {
				return fmt.Errorf("unknown GO_READ_ROUTES entry %q", v)
			}
			enabled[v] = true
		}
	}
	var db *store.Store
	if len(enabled) > 0 {
		db, e = database(ctx, true)
		if e != nil {
			return e
		}
		defer db.Close()
	}
	var modules map[string]bool
	if standalone {
		modules = plan.Legacy(control.ModuleNames())
	} else {
		if product.Configured() {
			return errors.New("VEYOPS_MODULES and installation presets require serve --standalone; do not use a migration proxy")
		}
		modules, e = control.Modules(os.Getenv("GO_CONTROL_MODULES"))
		if e != nil {
			return e
		}
	}
	var mount func(chi.Router)
	var socketDone <-chan error
	var worker *taskworker.Host
	var schedulers []func(context.Context)
	executor := env("TASK_EXECUTOR", "ts")
	if standalone {
		if os.Getenv("WORKER_ENABLED") == "false" || (os.Getenv("TASK_EXECUTOR") != "" && executor != "go") {
			return errors.New("standalone serve requires the embedded Go worker; clear WORKER_ENABLED=false and TASK_EXECUTOR=ts")
		}
		api := control.New(db, false)
		api.Plan = plan
		if err := api.RestoreModules(ctx); err != nil {
			return err
		}
		modules = plan.Legacy(control.ModuleNames())
		if err := checkProductHandoff(ctx, api, modules, false); err != nil {
			return err
		}
		executor = "go"
	}
	if executor != "go" && executor != "ts" {
		return errors.New("invalid TASK_EXECUTOR")
	}
	runWorker := executor == "go" && os.Getenv("WORKER_ENABLED") != "false"
	if modules["runtime-discovery"] && !runWorker {
		return errors.New("runtime-discovery requires the embedded Go worker")
	}
	if (modules["image-downloads"] || modules["image-operations"]) && !runWorker {
		return errors.New("image-downloads requires the embedded Go task worker")
	}
	if (modules["container-recovery"] || modules["container-recreation"]) && !runWorker {
		return errors.New("container-recovery requires the embedded Go task worker")
	}
	if len(modules) > 0 || runWorker {
		writer, e := database(ctx, false)
		if e != nil {
			return e
		}
		defer writer.Close()
		api := control.New(writer, os.Getenv("COOKIE_SECURE") == "true")
		api.Plan = plan
		scans := newScanSet(plan)
		api.MixedAppTransfers = !standalone
		api.MixedAgentTasks = !standalone
		api.ServiceClosing = ctx.Done()
		protectionEnabled := modules["service-protection-scheduler"] && os.Getenv("WORKER_ENABLED") != "false"
		if os.Getenv("WORKER_ENABLED") != "false" {
			active := modules
			if !runWorker {
				// These control schedulers also run alongside the TS task executor.
				active = map[string]bool{}
				for _, name := range []string{"address-sampling", "inspection-history", "service-protection-scheduler"} {
					active[name] = modules[name]
				}
			}
			if e := api.CheckBackgroundModules(ctx, active); e != nil {
				return e
			}
		}
		if runWorker || modules["application-packages"] || modules["agent-chat"] || modules["agent-providers"] || modules["service-sampling"] || modules["notification-inbox"] || modules["mount-directories"] || modules["monitor-capture"] || modules["registries"] || modules["docker-inventory"] || modules["config-file-results"] || modules["servers"] || modules["command-input"] || modules["credentials"] || modules["git-catalog"] || modules["environment-sets"] || modules["deployment-config"] {
			key, e := secrets.Key()
			if e != nil {
				return e
			}
			api.Vault, e = secrets.New(key)
			if e != nil {
				return e
			}
		}
		if standalone {
			modules = plan.Potential().Legacy(control.ModuleNames())
			protectionEnabled = modules["service-protection-scheduler"]
		}
		queue := workerQueue(api, modules, standalone)
		if standalone {
			release, e := queue.ReserveStandalone(ctx)
			if e != nil {
				return e
			}
			defer release()
			// A previous owner might have finished a change between the read-only
			// check and reservation. Refuse to start off an obsolete selection.
			if e = api.CheckModuleRevision(ctx); e != nil {
				return e
			}
		}
		if modules["registries"] {
			api.RegistryTransport, e = registryapi.ExtraCA(os.Getenv("NODE_EXTRA_CA_CERTS"))
			if e != nil {
				return e
			}
		}
		if modules["auth"] {
			password, e := api.Initialize(ctx, os.Getenv("ADMIN_PASSWORD"))
			if e != nil {
				return e
			}
			if password != "" {
				fmt.Fprintf(os.Stderr, "veyops generated initial password for root: %s\n", password)
			}
		}
		if target != nil && (modules["fleet-submissions"] || modules["docker-inventory"] || modules["operation-plans"] || modules["execution-graphs"] || modules["operation-schedules"] || modules["container-recreation"]) {
			api.SharedGraph = &control.SharedPlanGraph{Origin: target, Proxy: proxy(target)}
		}
		if modules["operation-plans"] && plan.Has("operations") {
			if e := api.SeedPlans(ctx); e != nil {
				return e
			}
		}
		if modules["settings"] && plan.Has("ai") {
			if err := api.ImportInitialProvider(ctx, env("DATA_DIR", "data")); err != nil {
				fmt.Fprintln(os.Stderr, "可选 AI 初始配置尚未导入，请检查配置和本地主密钥")
			}
		}
		if protectionEnabled && !runWorker {
			scans.add("AdvanceProtection", &schedulers, 15*time.Second, api.AdvanceProtection)
		}
		if modules["service-sampling"] && os.Getenv("WORKER_ENABLED") != "false" {
			if !runWorker {
				if err := api.CheckBackgroundModules(ctx, map[string]bool{"service-sampling": true}); err != nil {
					return err
				}
			}
			scans.add("SampleServices", &schedulers, 5*time.Second, api.SampleServices)
		}
		if modules["address-sampling"] && os.Getenv("WORKER_ENABLED") != "false" {
			scans.add("SampleDueAddresses", &schedulers, 5*time.Second, api.SampleDueAddresses)
		}
		if modules["inspection-history"] && os.Getenv("WORKER_ENABLED") != "false" {
			scans.add("SampleDueConfigurations", &schedulers, 15*time.Second, api.SampleDueConfigurations)
		}
		if runWorker {
			slots, err := strconv.Atoi(env("GO_WORKER_MAX_JOBS", env("WORKER_CONCURRENCY", "4")))
			if err != nil || slots < 1 || slots > 100 {
				return errors.New("invalid GO_WORKER_MAX_JOBS")
			}
			worker = taskworker.NewHost(queue, taskworker.SSH(queue, api.Vault), env("DATA_DIR", "data"), slots)
			worker.CleanAllArchivedLogs = standalone
			if queue.NodeActions != nil {
				api.NodeActionReady = func() bool { s := worker.State(); return plan.Allows("task", "NODE_ACTION") && s.Ready && !s.Draining }
			}
			// Mixed deployments retain a single Nest owner of fleet tasks.
			if standalone && modules["application-packages"] {
				worker.AppTransfer = api.AppTransfer
			}
			if standalone && modules["fleet-submissions"] {
				worker.DockerFleet = api.DockerFleet(env("DATA_DIR", "data"))
			}
			if standalone && modules["service-protection-jobs"] {
				worker.ServiceProtection = api.ProtectService
			}
			if standalone && modules["image-rebuilds"] {
				worker.ImageRebuild = api.RebuildImage
			}
			if standalone {
				worker.Maintenance = append(worker.Maintenance, api.ModuleSupervisor(queue))
				if plan.Installed("flows") {
					api.GraphRunner = graphadvance.New(writer)
					api.GraphRunner.HasModule = plan.Has
					api.GraphRunner.Resource = api.RunResource
					api.GraphRunner.Wake = worker.Wake
					api.GraphRunner.Guard = queue.CheckOwner
					scans.add("GraphTick", &worker.Maintenance, time.Second, func(ctx context.Context, _ int64) error { return api.GraphRunner.Tick(ctx) })
				}
				scans.add("GraphTriggerSweep", &worker.Maintenance, 3*time.Second, api.GraphTriggerSweep())
				scans.add("AgentFailureSweep", &worker.Maintenance, 5*time.Second, api.AgentFailureSweep(queue.CheckOwner))
				scans.add("ArtifactCleanupSweep", &worker.Maintenance, 3*time.Second, api.ArtifactCleanupSweep(queue.CheckOwner))
				scans.add("RetiredArchiveSweep", &worker.Maintenance, time.Hour, api.RetiredArchiveSweep())
				scans.add("RunRetentionSweep", &worker.Maintenance, time.Hour, api.RunRetentionSweep(queue.CheckOwner))
				scans.add("DependencyCacheSweep", &worker.Maintenance, time.Hour, func(_ context.Context, at int64) error { return depcache.Sweep(env("DATA_DIR", "data"), at) })
				scans.add("FlowNoticeSweep", &worker.Maintenance, 5*time.Second, api.FlowNoticeSweep(queue.CheckOwner))
			}
			api.WakeWorker = worker.Wake
			if protectionEnabled {
				scans.add("AdvanceProtection", &worker.Maintenance, 15*time.Second, api.AdvanceProtection)
			}
			worker.Connections = api.Connections
			if modules["image-downloads"] || modules["image-operations"] {
				worker.ImageDownload = api.ImageDownload(env("DATA_DIR", "data"))
				if modules["image-operations"] {
					scans.add("SweepImagePreviews", &worker.Maintenance, 10*time.Minute, api.SweepImagePreviews)
					worker.ImageDownload = api.ImageOperation(env("DATA_DIR", "data"))
					worker.ImageTransfer = api.ImageTransfer(env("DATA_DIR", "data"))
				}
			}
			worker.ConfigureFiles(api.Vault)
			worker.GraphRegistry = api.GraphRegistryAuth
			if modules["container-recreation"] {
				worker.ClaimRecovery = api.ClaimReplacement
			} else if modules["container-recovery"] {
				worker.ClaimRecovery = api.ClaimRecovery
			}
			if modules["runtime-discovery"] {
				scans.add("DiscoverRuntimes", &worker.Maintenance, 5*time.Second, api.DiscoverRuntimes)
			}
			if modules["monitor-sampling"] {
				scans.add("SampleDueHosts", &worker.Maintenance, 2*time.Second, api.SampleDueHosts)
			}
			if modules["monitor-snapshots"] || modules["monitor-sampling"] {
				scans.add("PruneMonitorSamples", &worker.Maintenance, time.Minute, api.PruneMonitorSamples)
			}
			if modules["service-log-collector"] {
				scans.add("CollectDueServiceLogs", &worker.Maintenance, 5*time.Second, api.CollectDueServiceLogs)
				scans.add("PruneServiceLogs", &worker.Maintenance, time.Minute, api.PruneServiceLogs)
			}
			if modules["external-jobs"] {
				scans.add("AdvanceExternalJobs", &worker.Maintenance, 15*time.Second, api.AdvanceExternalJobs)
			}
			if modules["notification-mail"] {
				scans.add("AdvanceNotificationMail", &worker.Maintenance, 5*time.Second, api.AdvanceNotificationMail)
			}
			if standalone || modules["servers"] {
				scans.add("ExtractLogs", &worker.Maintenance, 2*time.Second, api.ExtractLogs(queue.CheckOwner))
				scans.add("EventSweep", &worker.Maintenance, 3*time.Second, api.EventSweep(queue.CheckOwner))
				scans.add("NodeReportSweep", &worker.Maintenance, time.Minute, api.NodeReportSweep(queue.CheckOwner))
				scans.add("NodePreviewSweep", &worker.Maintenance, time.Minute, api.NodePreviewSweep(queue.CheckOwner))
			}
			if modules["operation-schedules"] {
				scans.add("AdvanceOperationSchedules", &worker.Maintenance, time.Second, api.AdvanceOperationSchedules)
			}
		}
		if standalone {
			if plan.Installed("wss") {
				var shutdown func()
				socketDone, shutdown, e = serveDevices(ctx, api)
				if e != nil {
					return e
				}
				defer shutdown()
			}
			if plan.Installed("mqtt") {
				schedulers = append(schedulers, api.RunMQTT)
			}

			for _, name := range plan.Potential().Bindings("timer") {
				if !scans.names[name] {
					return fmt.Errorf("timer %s selected but not registered", name)
				}
			}
		}
		mount = func(r chi.Router) {
			api.Register(r, modules, Version)
			if worker != nil {
				if standalone {
					r.Get("/readyz/modules", func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("Cache-Control", "no-store")
						ready := worker.State().Ready && writer.PingContext(r.Context()) == nil
						if !ready {
							w.WriteHeader(http.StatusServiceUnavailable)
						}
						_ = json.NewEncoder(w).Encode(map[string]any{"ready": ready, "installed": len(plan.InstalledNames()), "enabled": len(plan.Names()), "timers": len(plan.Bindings("timer"))})
					})
				}
				r.Get("/readyz/worker", func(w http.ResponseWriter, _ *http.Request) {
					s := worker.State()
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Cache-Control", "no-store")
					if !s.Ready {
						w.WriteHeader(503)
					}
					_ = json.NewEncoder(w).Encode(s)
				})
			}
		}
	}
	var web fs.FS
	root, e := os.OpenRoot(env("WEB_DIST", "apps/web/dist"))
	if e == nil {
		defer root.Close()
		web = root.FS()
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	listener, e := net.Listen("tcp", address)
	if e != nil {
		return e
	}
	server := &http.Server{Handler: newRouter(db, target, enabled, web, mount, plan), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	workerCtx, stopWorker := context.WithCancel(ctx)
	var background sync.WaitGroup
	for _, scan := range schedulers {
		background.Go(func() { scan(workerCtx) })
	}
	var workerDone chan error
	if worker != nil {
		workerDone = make(chan error, 1)
		go func() { workerDone <- worker.Run(workerCtx) }()
	}
	defer func() {
		stopWorker()
		background.Wait()
		if workerDone != nil {
			<-workerDone
		}
	}()
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case e := <-done:
		return e
	case e := <-socketDone:
		_ = server.Close()
		<-done
		return e
	case e := <-workerDone:
		workerDone = nil
		_ = server.Close()
		<-done
		return e
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if e := server.Shutdown(shutdown); e != nil {
		_ = server.Close()
	}
	e = <-done
	if errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return e
}
