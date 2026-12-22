package taskworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/tasklog"
	"github.com/Yui100901/veyops/internal/transport"
)

// A Host owns one polling loop. Request cancellation never reaches its jobs.
type Host struct {
	GraphRegistry     func(context.Context, *sql.Tx, GraphRegistry, bool) (string, error)
	ServiceProtection ProtectionExecutor
	ImageRebuild      RebuildImage
	// The standalone installation owns log reclamation for every task domain.
	CleanAllArchivedLogs bool
	ImageTransfer        func(context.Context, *Job, []Binding, func(context.Context) error, func(Binding, Result) error) error
	AppTransfer          func(context.Context, *Job, Binding, func(context.Context) error) Result
	DockerFleet          func(context.Context, *Job, Binding, func(context.Context) error) Result
	ImageDownload        func(context.Context, *Job, Binding, func(context.Context) error) Result
	// ClaimRecovery is polled under the same process lease and job budget as task execution.
	ClaimRecovery func(context.Context) (func(context.Context), error)
	// Maintenance loops stop and join before the worker releases its ownership.
	Maintenance            []func(context.Context)
	Connections            *transport.Limits
	cleanupCursor          string
	vault                  *secrets.Vault
	queue                  *Queue
	execute                Execute
	dir                    string
	maxJobs                int
	tick, drain, heartbeat time.Duration
	wake                   chan struct{}
	started                atomic.Bool
	mu                     sync.Mutex
	state                  State
}
type State struct {
	Ready     bool  `json:"ready"`
	Draining  bool  `json:"draining"`
	Active    int   `json:"active"`
	Pending   int   `json:"pending"`
	LastClaim int64 `json:"lastClaimAt"`
}

func NewHost(q *Queue, exec Execute, dir string, maxJobs int) *Host {
	return &Host{wake: make(chan struct{}, 1), Connections: &transport.Limits{}, queue: q, execute: exec, dir: dir, maxJobs: maxJobs, tick: time.Second, heartbeat: 2 * time.Second, drain: 15 * time.Second}
}

// Wake coalesces local enqueue notifications. Polling still finds externally committed work.
func (h *Host) Wake() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}
func (h *Host) jobDone() {
	h.update(func(s *State) { s.Active-- })
	h.Wake()
}
func (h *Host) State() State          { h.mu.Lock(); defer h.mu.Unlock(); return h.state }
func (h *Host) update(f func(*State)) { h.mu.Lock(); defer h.mu.Unlock(); f(&h.state) }
func (h *Host) backlog(ctx context.Context) error {
	var n int
	e := h.queue.db.QueryRowContext(ctx, "select count(*) from tasks where status='PENDING' and "+h.queue.eligible()).Scan(&n)
	if e == nil {
		h.update(func(s *State) { s.Pending = n })
	}
	return e
}
func (h *Host) Run(ctx context.Context) error {
	if !h.started.CompareAndSwap(false, true) {
		return errors.New("worker already started")
	}
	if h.maxJobs < 1 || h.maxJobs > 100 {
		return errors.New("invalid worker concurrency")
	}
	if e := os.MkdirAll(h.dir, 0700); e != nil {
		return e
	}
	if e := h.queue.own(ctx); e != nil {
		return e
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if h.queue.reserved == nil {
			_ = h.queue.release(cleanup)
		}
	}()
	// Verify both ledger and recovery before reporting readiness.
	if e := h.queue.recover(ctx); e != nil {
		return e
	}
	if h.queue.ConfigFiles && h.queue.Plan.Has("operations") {
		if e := h.queue.cleanPreviews(ctx); e != nil {
			return e
		}
		if e := h.cleanLogs(ctx); e != nil {
			return e
		}
	}
	if e := h.backlog(ctx); e != nil {
		return e
	}
	h.update(func(s *State) { s.Ready = true })
	maintenanceCtx, stopMaintenance := context.WithCancel(ctx)
	var maintenance sync.WaitGroup
	for _, loop := range h.Maintenance {
		maintenance.Go(func() { loop(maintenanceCtx) })
	}
	jobs, abort := context.WithCancel(context.Background())
	defer abort()
	var wg sync.WaitGroup
	defer func() {
		h.update(func(s *State) { s.Draining = true; s.Ready = false })
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		timer := time.NewTimer(h.drain)
		defer timer.Stop()
		renew := time.NewTicker(5 * time.Second)
		defer renew.Stop()
		for {
			select {
			case <-done:
				return
			case <-timer.C:
				abort()
			case <-renew.C:
				lease, stop := context.WithTimeout(context.Background(), 3*time.Second)
				e := h.queue.own(lease)
				stop()
				if e != nil {
					abort()
				}
			}
		}
	}()
	defer func() { stopMaintenance(); maintenance.Wait() }()
	tick := time.NewTicker(h.tick)
	defer tick.Stop()
	lastRecovery := time.Now()
	lastMaintenance := time.Now()
	for {
		if ctx.Err() != nil {
			return nil
		}
		if e := h.queue.own(ctx); e != nil {
			if ctx.Err() != nil {
				return nil
			}
			abort()
			return e
		}
		if h.queue.ConfigFiles && h.queue.Plan.Has("operations") && time.Since(lastMaintenance) >= 5*time.Minute {
			if e := h.queue.cleanPreviews(ctx); e != nil {
				if ctx.Err() != nil {
					return nil
				}
				return e
			}
			if e := h.cleanLogs(ctx); e != nil {
				if ctx.Err() != nil {
					return nil
				}
				return e
			}
			lastMaintenance = time.Now()
		}
		if time.Since(lastRecovery) >= 5*time.Second {
			if e := h.queue.recover(ctx); e != nil {
				if ctx.Err() != nil {
					return nil
				}
				return e
			}
			if e := h.backlog(ctx); e != nil {
				if ctx.Err() != nil {
					return nil
				}
				return e
			}
			lastRecovery = time.Now()
		}
		if h.ClaimRecovery != nil && h.queue.Plan.Has("containers") && ctx.Err() == nil && h.State().Active < h.maxJobs {
			work, e := h.ClaimRecovery(ctx)
			if e != nil {
				if ctx.Err() != nil {
					return nil
				}
				return e
			}
			if work != nil {
				h.update(func(s *State) { s.Active++; s.LastClaim = h.queue.now() })
				wg.Add(1)
				go func() { defer wg.Done(); defer h.jobDone(); work(jobs) }()
			}
		}
		for ctx.Err() == nil && h.State().Active < h.maxJobs {
			j, e := h.queue.claim(ctx)
			if e != nil {
				if ctx.Err() != nil {
					return nil
				}
				return e
			}
			if j == nil {
				break
			}
			h.update(func(s *State) { s.Active++; s.Pending = max(0, s.Pending-1); s.LastClaim = h.queue.now() })
			wg.Add(1)
			go func() { defer wg.Done(); defer h.jobDone(); h.runJob(jobs, j) }()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case <-h.wake:
		}
	}
}
func (h *Host) runJob(parent context.Context, j *Job) {
	var p Plan
	parseErr := json.Unmarshal(j.Raw, &p)
	// The original transfer protocol intentionally has no shell steps.
	// Supply exactly one internal step and never run caller-provided commands.
	if j.Kind == "APP_TRANSFER" {
		if h.AppTransfer == nil || len(p.Targets) != 1 || len(p.Steps) != 0 || p.GraphCommand != nil || p.Interactive || p.OperationChain != nil || p.CanvasWorkspace != nil {
			parseErr = errors.New("invalid application transfer plan")
		}
		p.Steps = []Step{{Key: "app-transfer", Name: "应用迁移"}}
	}
	// The binding is immutable throughout this attempt. Authorization is
	// still checked in the transaction for each dispatch and log append.
	if parseErr == nil && j.Kind == "GRAPH_MODULE" && len(p.Targets) == 1 {
		j.graph, j.graphServer = p.GraphCommand, p.Targets[0].ID
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stopped := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(h.heartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-stopped:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				requested, e := h.queue.renew(ctx, j)
				if e != nil || requested {
					cancel()
					return
				}
			}
		}
	}()
	if j.Kind == "NODE_ACTION" {
		h.runNodeJob(ctx, j)
		close(stopped)
		<-done
		return
	}
	forced := ""
	if j.Kind == "SERVICE_PROTECTION" {
		if e := h.runProtection(ctx, j, p, parseErr); e == nil || errors.Is(e, errImageDeferred) {
			close(stopped)
			<-done
			return
		}
		forced = "NEEDS_ATTENTION"
	} else if j.Kind == "IMAGE_REBUILD" {
		if e := h.runRebuild(ctx, j); e == nil {
			close(stopped)
			<-done
			return
		}
		forced = "NEEDS_ATTENTION"
	} else if parseErr != nil || p.MaxParallel < 1 || p.Timeout < 1 || (p.Strategy != "SEQUENTIAL" && p.Strategy != "PARALLEL" && !(j.Kind == "COMMAND" && p.Strategy == "BATCHED" && h.queue.CommandBatches != nil && h.queue.CheckNodeCommand != nil && !p.Interactive && p.OperationChain == nil && len(p.Steps) == 1)) || (p.OperationChain == nil && len(p.Steps) == 0) {
		forced = "FAILED"
	} else if j.Kind == "GRAPH_MODULE" && (p.GraphCommand == nil || p.CanvasWorkspace == nil || p.Interactive || p.OperationChain != nil || len(p.Targets) != 1) {
		forced = "FAILED"
	} else if j.Kind == "DOCKER_FLEET" && (h.DockerFleet == nil || len(p.Targets) != 1 || len(p.Steps) != 1 || p.Steps[0].Command != "" || p.Interactive || p.OperationChain != nil) {
		forced = "FAILED"
	} else if j.Kind == "IMAGE_OPERATION" && (h.ImageDownload == nil || len(p.Targets) == 0 || (!h.queue.ImageOperations && len(p.Targets) != 1) || len(p.Steps) != 1 || p.Steps[0].Command != "" || p.Interactive || p.OperationChain != nil) {
		forced = "FAILED"
	} else {
		pending, e := h.queue.members(ctx, j, p)
		if e != nil {
			forced = "NEEDS_ATTENTION"
		} else if j.Kind == "IMAGE_OPERATION" && groupedImage(j) {
			e = h.runImageTransfer(ctx, j, p, pending)
			if errors.Is(e, errImageDeferred) {
				close(stopped)
				<-done
				return
			}
			if e != nil {
				forced = "NEEDS_ATTENTION"
			}
		} else if p.Strategy == "BATCHED" {
			if e = h.dispatchBatches(ctx, j, p, pending); e != nil && !errors.Is(e, context.Canceled) {
				forced = "NEEDS_ATTENTION"
			}
		} else if e = h.dispatch(ctx, j, p, pending); e != nil && !errors.Is(e, context.Canceled) {
			forced = "NEEDS_ATTENTION"
		}
	}
	close(stopped)
	<-done
	if parent.Err() != nil {
		forced = "NEEDS_ATTENTION"
	}
	cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	// On a stale lease the recovery owner alone settles the unfinished receipts.
	_ = h.queue.finish(cleanup, j, forced)
}

type outcome struct {
	result Result
	err    error
}

func (h *Host) dispatch(ctx context.Context, j *Job, p Plan, pending []Binding) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	limit := min(p.MaxParallel, len(pending))
	if p.Strategy == "SEQUENTIAL" {
		limit = 1
	}
	active := 0
	finished := make(chan outcome, limit)
	defer func() {
		cancel()
		for active > 0 {
			<-finished
			active--
		}
	}()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for len(pending) > 0 || active > 0 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for i := 0; i < len(pending) && active < limit; {
			b := pending[i]
			host := net.JoinHostPort(b.Target.Host, strconv.Itoa(b.Target.Port))
			release, ok := h.Connections.TryAcquire(host, j.Kind == "CONFIG_FILE" || j.Kind == "IMAGE_OPERATION" || j.Kind == "DOCKER_FLEET" || j.Kind == "APP_TRANSFER")
			if !ok {
				if p.Strategy == "SEQUENTIAL" {
					break
				}
				i++
				continue
			}
			ok, e := h.queue.admit(ctx, j, b)
			if errors.Is(e, errBatchBlocked) {
				release()
				pending = nil
				break
			}
			if e != nil {
				release()
				return e
			}
			if !ok {
				release()
				if p.Strategy == "SEQUENTIAL" {
					break
				}
				i++
				continue
			}
			pending = append(pending[:i], pending[i+1:]...)
			active++
			go func() {
				r, e := h.runTarget(ctx, j, b, p)
				release()
				finished <- outcome{r, e}
			}()
		}
		if len(pending) == 0 && active == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		case o := <-finished:
			active--
			if o.err != nil {
				return o.err
			}
			if p.Strategy == "BATCHED" && o.result.Status != "SUCCESS" && (o.result.Status != "FAILED" || p.FailurePolicy == "STOP") {
				// Drain already admitted commands. Never guess about a missing receipt.
				pending = nil
			}
			if o.result.Status != "SUCCESS" && p.Strategy == "SEQUENTIAL" && p.FailurePolicy == "STOP" {
				return nil
			}
		}
	}
	return nil
}
func (h *Host) runTarget(ctx context.Context, j *Job, b Binding, p Plan) (Result, error) {
	var logs *tasklog.TargetWriter
	closeLogs := func() error {
		if logs == nil {
			return nil
		}
		err := logs.Close()
		logs = nil
		return err
	}
	defer closeLogs()
	// Remote stream output is serialized by sink. Fence the entire append and size update
	// even when the validated handles are reused between packets.
	appendLog := func(tx *sql.Tx, data []byte) error {
		if logs == nil {
			if path.Base(j.LogKey) != j.ID+".log" {
				return errors.New("invalid task log identity")
			}
			var err error
			logs, err = tasklog.OpenTargetWriter(h.dir, j.LogKey, b.Target.ID)
			if err != nil {
				return err
			}
		}
		size, err := logs.Append(data)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, h.queue.sql("update tasks set log_size_bytes=$1 where id=$2"), size, j.ID)
		return err
	}
	emit := func(data []byte) error {
		return h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error { return appendLog(tx, data) })
	}
	check := func(ctx context.Context) error {
		return h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error { return h.queue.checkDispatch(ctx, tx, j) })
	}
	probe := h.execute
	if h.vault != nil && p.OperationChain != nil {
		// Routing facts are an internal stdout-only protocol. Credential redaction
		// must not change an OS identifier or select a different release branch.
		probe = func(ctx context.Context, t Target, command string, emit func([]byte) error, guard func(context.Context) error) Result {
			return sshRun(ctx, h.queue, h.vault, t, command, []byte{}, emit, guard, nil)
		}
	}
	steps, result := p.route(ctx, b.Target, probe, check)
	var workspace *canvasSession
	first := true
	if j.Kind == "GRAPH_MODULE" {
		workspace, first = p.graphSession(steps)
		if workspace == nil {
			result, steps = failed("", "执行图命令绑定无效"), nil
		}
	} else if p.CanvasWorkspace != nil && result.Status == "SUCCESS" {
		if j.Kind != "OPERATION_PLAN" || p.OperationChain == nil {
			result, steps = failed("", "工作区任务类型无效"), nil
		} else {
			var err error
			workspace, err = p.CanvasWorkspace.session(b.RowID, steps)
			if err != nil {
				result, steps = failed("", err.Error()), nil
			}
		}
	}
	attempt := 0
	for i := 0; i < len(steps); i++ {
		s := steps[i]
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		if j.graph != nil && j.graph.Deadline > 0 && h.queue.now() >= j.graph.Deadline {
			result = Result{Status: "TIMED_OUT", Message: "整链时限已到，未发送下一步"}
			break
		}
		id, e := h.queue.beginStepAttempt(ctx, j, b, s, i, attempt, func(tx *sql.Tx) error {
			if attempt > 0 {
				return appendLog(tx, []byte(fmt.Sprintf("\n[%s] 步骤 %d/%d · 重试 %d/%d\n", b.Target.ID, i+1, len(steps), attempt, j.graph.Retry.Count)))
			}
			return appendLog(tx, []byte(fmt.Sprintf("\n[%s] 步骤 %d/%d\n", b.Target.ID, i+1, len(steps))))
		})
		if e != nil {
			return result, e
		}
		seconds := s.Timeout
		if seconds <= 0 {
			seconds = p.Timeout
		}
		step, stop := j.graph.stepContext(ctx, seconds)
		var install *dependencyInstall
		if j.graph != nil && j.graph.Cache != nil && s.Key == "install" {
			install = h.startDependencyInstall(step, j, b.Target, *workspace, &s, first && i == 0, check)
		}
		specs := j.graph.stepReports(s)
		var before []reportFile
		if specs != nil {
			if first && i == 0 {
				before = make([]reportFile, len(specs))
			} else {
				before = h.readReports(step, b.Target, *workspace, specs, "stat", check)
			}
		}
		var r Result
		if j.Kind == "APP_TRANSFER" {
			r = h.AppTransfer(step, j, b, check)
			result = r
		} else if j.Kind == "DOCKER_FLEET" {
			r = h.DockerFleet(step, j, b, check)
			result = r
		} else if j.Kind == "GRAPH_MODULE" && p.GraphCommand.Checkout && p.GraphCommand.History == nil {
			r = h.checkoutGraph(step, j, b.Target, workspace, steps, i, emit, check)
		} else if j.Kind == "GRAPH_MODULE" && s.Key == "docker-build" {
			r = h.graphImageBuild(step, j, b.Target, workspace, first && i == 0)
		} else if j.Kind == "GRAPH_MODULE" && (s.Key == "capture" || s.Key == "materialize") {
			r = h.graphPaths(step, j, b.Target, workspace, first && i == 0)
		} else if j.Kind == "GRAPH_MODULE" && (p.GraphCommand.EnvironmentDigest != "" || p.GraphCommand.BuildDigest != "") {
			r = h.runGraphWithSecrets(step, j, b.Target, workspace, s, first && i == 0, emit, check)
		} else if j.Kind == "IMAGE_OPERATION" {
			r = h.ImageDownload(step, j, b, check)
			result = r
		} else if j.Kind == "CONFIG_FILE" {
			r = h.configChange(step, j, b)
		} else if p.Interactive {
			if h.vault == nil || j.Kind != "COMMAND" {
				r = failed("", "交互服务不可用")
			} else {
				r = sshRun(step, h.queue, h.vault, b.Target, s.Command, nil, emit, check, h.inputs(j, b))
			}
		} else {
			command := s.Command
			if workspace != nil {
				command = workspace.script(s, first && i == 0, i == len(steps)-1, result.Status == "SUCCESS")
			}
			r = h.execute(step, b.Target, command, emit, check)
		}
		if install != nil {
			h.finishDependencyInstall(step, install, &r)
		}
		if specs != nil {
			r = h.collectReports(step, r, b.Target, *workspace, specs, before, check)
		}
		stop()
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		if delay := j.graph.retryDelay(s, r, attempt); delay > 0 && i+1 == len(steps) {
			if j.graph.Deadline == 0 || h.queue.now()+delay.Milliseconds() < j.graph.Deadline {
				// Persist the failed attempt before waiting. Lease loss during
				// backoff enters normal recovery and never replays this task.
				if err := h.queue.receipt(ctx, j, id, true, r); err != nil {
					return r, err
				}
				select {
				case <-ctx.Done():
					return r, ctx.Err()
				case <-time.After(delay):
				}
				attempt++
				first = false
				i--
				continue
			}
		}
		if r.Status != "SUCCESS" {
			result = r
		}
		stopOnFailure := r.Status != "SUCCESS" && (r.Status != "FAILED" || s.FailurePolicy != "CONTINUE")
		if i+1 == len(steps) || stopOnFailure {
			if err := closeLogs(); err != nil {
				return result, err
			}
			return result, h.queue.finishTarget(ctx, j, id, b.RowID, r, result)
		}
		if e = h.queue.receipt(ctx, j, id, true, r); e != nil {
			return r, e
		}
	}
	if e := h.queue.receipt(ctx, j, b.RowID, false, result); e != nil {
		return result, e
	}
	return result, nil
}
