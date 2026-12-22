package taskworker

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/depcache"
	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/google/uuid"
)

//go:embed dependency_cache.py
var cacheHelper string

type dependencyInstall struct {
	binding        depcache.Binding
	manifest       depcache.Manifest
	receipt        depcache.Receipt
	root, identity string
	target         Target
	check          func(context.Context) error
}

// Derive namespace and trust exclusively from the admitted run. The client
// can request bypass/rebuild, never supply another project's cache key.
func (h *Host) cacheBinding(ctx context.Context, j *Job, t Target, s Step) (depcache.Binding, bool) {
	var raw, project, actor, flow, node string
	var version int64
	b := depcache.Binding{Config: *j.graph.Cache, Mode: "USE"}
	err := h.queue.db.QueryRowContext(ctx, h.queue.sql(`select r.inputs_json,r.project_id,r.created_by,r.flow_id,r.version,n.node_id
 from execution_flow_runs r join execution_node_runs n on n.run_id=r.id
 where n.task_id=$1 and r.id=$2 and r.execution_server_id=$3 and n.node_type='BUILD'`), j.ID, j.graph.RunID, t.ID).Scan(&raw, &project, &actor, &flow, &version, &node)
	var input struct {
		Trigger               struct{ Kind, TriggerID, RuleID, Ref, UpstreamFlowID string }
		Delivery              *runledger.Delivery
		ResourceEnvironmentID string
		Simplified            struct {
			DependencyCache string
			Sources         []GraphCheckout
			WorkspaceSource *GraphHistory
		}
	}
	if err != nil || json.Unmarshal([]byte(raw), &input) != nil {
		return b, false
	}
	if mode := input.Simplified.DependencyCache; mode != "" {
		b.Mode = mode
	}
	sources := input.Simplified.Sources
	for i, c := range sources {
		// Exact branches share dependency downloads across commits. Fixed
		// revisions, unclassified refs and workspace replays stay separate.
		if strings.HasPrefix(c.Source.Ref, "refs/heads/") {
			sources[i].Source.CommitSHA = ""
		}
	}
	b.Bucket = depcache.Bucket(project, t.ID, flow, node)
	b.Trust = runledger.Hash([]any{b.Bucket, t, version, actor, input.Delivery, input.ResourceEnvironmentID, input.Trigger, sources, input.Simplified.WorkspaceSource, s.Directory, s.Command})
	return b, b.Valid()
}

func (h *Host) startDependencyInstall(ctx context.Context, j *Job, t Target, w canvasSession, s *Step, first bool, guard func(context.Context) error) *dependencyInstall {
	c := j.graph.Cache
	d := &dependencyInstall{target: t, check: guard, receipt: depcache.Receipt{Tool: c.Tool, Capacity: c.MaxMiB, Status: "UNAVAILABLE"}}
	if j.graph.EnvironmentDigest != "" || j.graph.BuildDigest != "" {
		d.receipt.Status = "BYPASS_SECRETS"
		return d
	}
	if first || h.vault == nil || guard(ctx) != nil {
		return d
	}
	var ok bool
	d.binding, ok = h.cacheBinding(ctx, j, t, *s)
	if !ok {
		return d
	}
	if d.binding.Mode == "SKIP" {
		d.receipt.Status = "SKIP"
		return d
	}
	// There are no graph exports or command credentials on this channel.
	w.exports = ""
	w.retention = "ALWAYS_KEEP"
	probe := w.script(Step{Directory: s.Directory, Command: d.command("probe")}, false, false, true)
	var output bytes.Buffer
	probeCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	result := sshRun(probeCtx, h.queue, h.vault, t, probe, []byte{}, func(p []byte) error {
		if output.Len()+len(p) > 2<<20 {
			return errors.New("large dependency lock")
		}
		_, err := output.Write(p)
		return err
	}, guard, nil)
	if result.Status != "SUCCESS" || json.Unmarshal(output.Bytes(), &d.manifest) != nil {
		return d
	}
	if !d.manifest.Valid(c.Tool) {
		d.receipt.Status = "UNPINNED"
		return d
	}
	f, n, status := d.binding.Restore(h.dir, d.manifest, h.queue.now())
	var data io.Reader = strings.NewReader("0 end\n")
	if f != nil {
		defer f.Close()
		data = f
	}
	if status == "UNAVAILABLE" {
		return d
	}
	d.root = "/tmp/veyops-deps-" + strings.ReplaceAll(uuid.NewString(), "-", "")
	var identity strings.Builder
	prepare, stop := context.WithTimeout(ctx, 45*time.Second)
	defer stop()
	result = sshInput(prepare, h.queue, h.vault, t, d.command("restore"), data, func(p []byte) error {
		if identity.Len()+len(p) > 80 {
			return errors.New("invalid dependency directory")
		}
		_, err := identity.Write(p)
		return err
	}, guard, nil, nil)
	if result.Status != "SUCCESS" || identity.Len() == 0 {
		d.root = ""
		return d
	}
	d.identity = strings.TrimSpace(identity.String())
	d.receipt.Status, d.receipt.Restored = status, n
	exports := "export VEYOPS_DEPENDENCY_CACHE=" + canvasQuote(d.root) + "\n"
	if c.Tool == "NPM" {
		exports += "export npm_config_cache=\"$VEYOPS_DEPENDENCY_CACHE\"\n"
	}
	s.Command = exports + s.Command
	return d
}

func (d *dependencyInstall) command(operation string) string {
	return fmt.Sprintf("exec python3 -I -S -c %s %s %s %s %s %d %s", canvasQuote(cacheHelper), operation, d.binding.Tool, canvasQuote(d.binding.Lock), canvasQuote(d.root), d.binding.MaxMiB<<20, canvasQuote(d.identity))
}

func (h *Host) finishDependencyInstall(ctx context.Context, d *dependencyInstall, r *Result) {
	r.Cache = &d.receipt
	if d.root == "" || ctx.Err() != nil {
		return
	}
	capture, stop := context.WithTimeout(ctx, 45*time.Second)
	defer stop()
	if r.Status != "SUCCESS" {
		if r.Status == "FAILED" && r.Phase == "DISPATCHED" && r.Exit != nil {
			sshRun(capture, h.queue, h.vault, d.target, d.command("discard"), []byte{}, func([]byte) error { return nil }, d.check, nil)
		}
		return
	}
	pins, _ := json.Marshal(d.manifest.Pins)
	called := false
	n, err := d.binding.Save(h.dir, d.manifest, h.queue.now(), func(dst io.Writer) error {
		called = true
		result := sshRun(capture, h.queue, h.vault, d.target, d.command("save"), pins, func(p []byte) error {
			_, err := dst.Write(p)
			return err
		}, d.check, nil)
		if result.Status != "SUCCESS" {
			return errors.New("cannot collect dependencies")
		}
		return d.check(capture)
	})
	if !called {
		sshRun(capture, h.queue, h.vault, d.target, d.command("discard"), []byte{}, func([]byte) error { return nil }, d.check, nil)
	}
	if err == nil {
		d.receipt.Saved = n
	}
}
