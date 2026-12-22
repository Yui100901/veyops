package taskworker

import (
	"context"
	"database/sql"

	"encoding/json"
	"slices"

	"github.com/Yui100901/veyops/internal/buildreport"
	"github.com/Yui100901/veyops/internal/depcache"
	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/Yui100901/veyops/internal/workspace"
	"github.com/google/uuid"
)

// Only the standalone owner claims these rows. A key prefix by itself is
// insufficient: the run, node, task, target and current admission must agree.
const linkedGraphTask = `tasks.task_type='GRAPH_MODULE' and tasks.origin='USER' and tasks.deleted_at is null
 and exists(select 1 from execution_node_runs n join execution_flow_runs r on r.id=n.run_id
 join task_targets x on x.task_id=n.task_id and x.server_id=r.execution_server_id
 where n.task_id=tasks.id and n.status='RUNNING' and n.dispatch_json is null
 and tasks.idempotency_key='execution-flow:'||n.id||':go-command-v1'
 and r.created_by=tasks.created_by and r.project_id=tasks.project_id and r.deleted_at is null
 and r.execution_admitted_at is not null and r.status in ('RUNNING','CANCEL_REQUESTED'))`

// GraphCommand is issued exclusively by the transactional graph runner.
type GraphCommand struct {
	Cache              *depcache.Config  `json:"dependencyCache,omitempty"`
	Reports            buildreport.Specs `json:"reports,omitempty"`
	Deadline           int64             `json:"deadline,omitempty"`
	Retry              *GraphRetry       `json:"retry,omitempty"`
	InterruptedCleanup bool              `json:"interruptedCleanup,omitempty"`
	BuildDigest        string            `json:"buildDigest,omitempty"`
	EnvironmentDigest  string            `json:"environmentDigest,omitempty"`
	History            *GraphHistory     `json:"workspaceSource,omitempty"`
	Checkout           bool              `json:"checkout,omitempty"`
	RunID              string            `json:"runId"`
	NodeRowID          string            `json:"nodeRowId"`
	Token              string            `json:"token"`
	First              bool              `json:"first"`
	Cleanup            bool              `json:"cleanup"`
	Inputs             []GraphInput      `json:"inputs,omitempty"`
	Outputs            []GraphPath       `json:"outputs,omitempty"`
	ServiceID          string            `json:"serviceId,omitempty"`
	Images             []GraphImage      `json:"images,omitempty"`
	Build              *GraphBuild       `json:"build,omitempty"`
	Reviews            []GraphReview     `json:"reviews,omitempty"`
}

func (p Plan) graphSession(steps []Step) (*canvasSession, bool) {
	g := p.GraphCommand
	if g == nil || p.CanvasWorkspace == nil || p.CanvasWorkspace.ServiceID != g.ServiceID || g.First && g.Cleanup {
		return nil, false
	}
	if g.InterruptedCleanup && (!g.Cleanup || len(steps) != 1 || steps[0].Key != "cleanup" || steps[0].Command != ":" || g.Deadline != 0 || g.Retry != nil) {
		return nil, false
	}
	if u, err := uuid.Parse(g.Token); err != nil || u.String() != g.Token {
		return nil, false
	}
	s, err := p.CanvasWorkspace.session(g.RunID, steps)
	if err != nil {
		return nil, false
	}
	if g.History != nil && (!g.First || g.Cleanup || len(steps) == 0 || steps[0].Key != "materialize" || len(p.Targets) != 1 || !g.History.Valid(p.Targets[0])) {
		return nil, false
	}
	if len(g.Inputs) > 0 {
		if len(p.Targets) != 1 || len(g.Inputs) > 20 || g.Cleanup || len(g.Outputs)+len(g.Images) > 0 {
			return nil, false
		}
		for _, i := range g.Inputs {
			if !i.Valid(p.Targets[0]) || i.Source != "CURRENT" && (len(steps) == 0 || steps[0].Key != "materialize") {
				return nil, false
			}
			s.exports += i.exports(g.RunID)
		}
	}
	if g.Cleanup {
		s.exports = ""
	}
	for _, step := range steps {
		if len(s.exports)+len(canvasQuote(step.Command))+len(canvasQuote(step.Directory))+len(s.parent) > 120*1024 {
			return nil, false
		}
	}
	s.marker = ".veyops-owner-" + g.Token
	s.retention = "ALWAYS_KEEP"
	if g.Cleanup {
		s.retention = "ALWAYS_CLEAN"
	}
	return s, g.First
}

// Recheck the linkage immediately before admitting, opening SSH, dispatching
// and logging. A cancellation or revoked principal cannot start a later step.
func (q *Queue) checkGraphCommand(ctx context.Context, tx *sql.Tx, j *Job) error {
	if !q.GraphCommands || j.graph == nil || j.graphServer == "" {
		return ErrLease
	}
	g := j.graph
	var raw, node, kind, platform string
	err := tx.QueryRowContext(ctx, q.sql(`select r.inputs_json,n.node_id,n.node_type,coalesce(s.os_type,'') from execution_flow_runs r join servers s on s.id=r.execution_server_id
 join execution_node_runs n on n.run_id=r.id join users u on u.id=r.created_by join projects p on p.id=r.project_id
 where r.id=$1 and n.id=$2 and n.task_id=$3 and r.execution_server_id=$4
 and n.status='RUNNING' and (r.status='RUNNING' or ($6 and r.status='CANCEL_REQUESTED' and n.node_type='END')) and r.execution_admitted_at is not null and (n.node_type='CHECKOUT')=$5
 and r.deleted_at is null and p.deleted_at is null and u.status='ACTIVE' and u.role in ('ADMIN','OPERATOR') and u.must_change_password=0`), g.RunID, g.NodeRowID, j.ID, j.graphServer, g.Checkout, g.InterruptedCleanup).Scan(&raw, &node, &kind, &platform)
	if err == sql.ErrNoRows || workspace.WindowsTarget(platform) {
		return ErrLease
	}
	if err != nil {
		return err
	}
	var meta struct {
		Operation       map[string]any
		Delivery        *runledger.Delivery
		DeploymentFence *runledger.Fence
		BuildAccess     *BuildAccess
	}
	if json.Unmarshal([]byte(raw), &meta) != nil {
		return ErrLease
	}
	if g.Cache != nil && (!g.Cache.Valid() || kind != "BUILD" || g.Cleanup || g.Checkout) {
		return ErrLease
	}
	if g.Reports != nil && (!g.Reports.Valid() || g.Cleanup || g.Checkout || kind != "CHECK" && kind != "BUILD" && kind != "SHELL") {
		return ErrLease
	}
	if g.Retry != nil && (kind != "CHECK" && kind != "BUILD" || !g.Retry.Valid() || g.Build != nil || meta.DeploymentFence != nil && slices.Contains(meta.DeploymentFence.Writes, node)) {
		return ErrLease
	}
	if meta.BuildAccess.ForNode(node) != g.BuildDigest || g.BuildDigest != "" && g.EnvironmentDigest != "" {
		return ErrLease
	}
	if !g.Cleanup && meta.Operation != nil {
		if live, e := runledger.OperationLive(ctx, tx, g.RunID); e != nil || !live {
			return ErrLease
		}
	}
	if !g.Cleanup && (meta.Delivery.Check(ctx, tx) != nil || runledger.CheckBoundary(ctx, tx, g.RunID, meta.DeploymentFence) != nil) {
		return ErrLease
	}
	if f := meta.DeploymentFence; f != nil && f.Approval == "" && slices.Contains(f.Writes, node) {
		if f.CheckOwner(ctx, tx, g.RunID) != nil {
			return ErrLease
		}
	}
	if len(g.Inputs) > 0 || g.ServiceID != "" {
		var project string
		if err := tx.QueryRowContext(ctx, "select project_id from execution_flow_runs where id=$1", g.RunID).Scan(&project); err != nil {
			return err
		}
		if g.ServiceID != "" {
			var ids []string
			for _, i := range g.Inputs {
				ids = append(ids, i.DefinitionID)
			}
			if _, _, err := CheckGraphService(ctx, tx, project, g.ServiceID, ids); err != nil {
				return err
			}
		}
		for _, i := range g.Inputs {
			if i.Source == "UPSTREAM" {
				if err := i.checkUpstream(ctx, tx, g.RunID); err != nil {
					return err
				}
			}
			if err := i.Definition().current(ctx, tx, project); err != nil {
				return err
			}
		}
	}
	if err := CheckGraphReviews(ctx, tx, g.RunID, g.Reviews); err != nil {
		return err
	}
	if err := g.checkRelaySources(ctx, tx, j.graphServer); err != nil {
		return err
	}
	return CheckGraphAutomation(ctx, tx, g.RunID)
}
