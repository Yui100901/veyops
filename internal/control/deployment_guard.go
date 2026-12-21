package control

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/Yui100901/veyops/internal/runledger"
)

// An environment is an authorization label. Aliases pointing at the same
// service on the same machine must not create independent deployment locks.
func deploymentKey(project string, p *controlRunPlan) string {
	simple := obj(p.snapshot["simplified"])
	kind, scope := "service", field(simple, "serviceId")
	if shared := field(obj(simple["deployment"]), "scope"); shared != "" {
		kind, scope = "scope", shared
	}
	return runledger.Hash([]string{project, p.server, kind, scope})
}

func isBaselineConflict(err error) bool {
	return errors.Is(err, runledger.ErrUnknown) || errors.Is(err, runledger.ErrChanged) || errors.Is(err, runledger.ErrBusy) || errors.Is(err, runledger.ErrGrant)
}
func deploymentProblem(err error) error {
	if isBaselineConflict(err) {
		return reject(409, err.Error())
	}
	return err
}
func (q *request) previewDeployment(project string, p *controlRunPlan) (*runledger.Baseline, error) {
	key := deploymentKey(project, p)
	s, err := runledger.Read(q.Context(), q.db(), key)
	if err != nil {
		return nil, deploymentProblem(err)
	}
	b := s.Baseline(key)
	if err = b.Check(s); err != nil {
		return nil, deploymentProblem(err)
	}
	return &b, nil
}
func (q *request) checkBaseline(r releaseRequest) error {
	if r.Baseline == nil {
		return runledger.ErrChanged
	}
	s, err := runledger.Read(q.Context(), q.db(), r.Baseline.Key)
	if err != nil {
		return err
	}
	return r.Baseline.Check(s)
}

// The producer's position follows an artifact through upstream triggers
// and retries. A deliberate manual rollback receives a fresh position.
func (q *request) bindRunOrder(in graphStart, p *controlRunPlan) (int64, string, error) {
	n, err := runledger.Next(q.Context(), q.tx, in.project)
	if err != nil {
		return 0, "", err
	}
	p.snapshot["runNumber"] = n
	trigger := obj(p.snapshot["trigger"])
	parent := in.retryOf
	if parent == "" {
		parent = field(trigger, "upstreamRunId")
	}
	if parent == "" {
		parent = in.upstreamRun
	}
	ref := ""
	if parent != "" {
		var raw string
		var prev struct {
			SourceOrder int64
			SourceRef   string
		}
		if err = q.row("select inputs_json from execution_flow_runs where id=? and project_id=?", parent, in.project).Scan(&raw); err != nil {
			return 0, "", err
		}
		if json.Unmarshal([]byte(raw), &prev) != nil {
			return 0, "", reject(409, "来源运行快照无效")
		}
		n, ref = prev.SourceOrder, prev.SourceRef
	} else if field(trigger, "ref") != "" {
		ref = runledger.Hash([]any{[]any{trigger["repositoryId"], trigger["ref"]}})
	} else {
		var refs []any
		for _, item := range items(at(p.snapshot, "simplified", "sources")) {
			src := obj(at(item, "source"))
			refs = append(refs, []any{src["repositoryId"], src["ref"]})
		}
		if len(refs) > 0 {
			ref = runledger.Hash(refs)
		}
	}
	// A verified ancestor received after HEAD is buildable, but cannot be
	// promoted as a newer deployment or supersede newer running work.
	if trigger["historicalPush"] == true {
		n = 0
	}
	p.snapshot["sourceOrder"], p.snapshot["sourceRef"] = n, ref
	return n, ref, nil
}
func (q *request) bindDeployment(in graphStart, p *controlRunPlan, run string, t int64) error {
	order, ref, err := q.bindRunOrder(in, p)
	if err != nil {
		return err
	}
	simple := obj(p.snapshot["simplified"])
	d := obj(simple["deployment"])
	if p.approval == nil && field(simple, "serviceId") == "" && d == nil {
		return nil
	}
	var writes []string
	for _, id := range p.selection.Selected {
		n := findObject(items(p.flow["nodes"]), "id", id)
		if n["type"] == "SHELL" && (d["writeNodeId"] == nil || d["writeNodeId"] == id) {
			writes = append(writes, id)
		}
	}
	if p.approval == nil && len(writes) == 0 {
		return nil
	}
	key := deploymentKey(in.project, p)
	f := runledger.Fence{Baseline: runledger.Baseline{Key: key}, Order: order, Source: ref, Automatic: in.triggerType != "" || in.retryOf != "", Ordered: d["sourcePolicy"] == "SUBMISSION", Writes: writes, Verification: field(d, "verificationNodeId")}
	if r := p.approval; r != nil {
		if r.Baseline == nil || r.Baseline.Key != key || r.ConfigurationHash != in.expected || r.EnvironmentID != q.approvedEnvironment {
			return deploymentProblem(runledger.ErrChanged)
		}
		f.Baseline, f.Approval, f.Environment, f.Digest = *r.Baseline, r.ID, r.EnvironmentID, r.ConfigurationHash
		f.PlanHash = p.digest
		f.Reviewers = []string{r.RequesterID, r.ReviewerID}
		f.Grant, err = f.Authority(q.Context(), q.db())
		if err != nil {
			return deploymentProblem(err)
		}
		if err = f.Reserve(q.Context(), q.tx, run, t); err != nil {
			return deploymentProblem(err)
		}
		if err = q.invalidateApprovals(r, run); err != nil {
			return err
		}
	}
	p.snapshot["deploymentFence"] = f
	return nil
}

func (q *request) invalidateApprovals(current *releaseRequest, run string) error {
	rows, err := q.rows("select value_json from system_settings where key like ?", releaseRequestPrefix+"%")
	if err != nil {
		return err
	}
	for _, row := range rows {
		var r releaseRequest
		if json.Unmarshal([]byte(field(row, "value_json")), &r) != nil {
			return reject(409, "发布申请记录无效")
		}
		if r.ID == current.ID || r.Baseline == nil || r.Baseline.Key != current.Baseline.Key || r.Status != "PENDING" && r.Status != "APPROVED" {
			continue
		}
		r.Status, r.StaleReason, r.ChangedByRun = "STALE", runledger.ErrChanged.Error(), run
		if _, err = q.recordRelease(r, "release.invalidate"); err != nil {
			return err
		}
	}
	return nil
}
func (q *request) unknownDeployments() (any, error) {
	rows, err := q.rows("select key,value_json from system_settings where key like ?", runledger.TargetPrefix+"%")
	if err != nil {
		return nil, err
	}
	out := []object{}
	for _, row := range rows {
		var s runledger.State
		if json.Unmarshal([]byte(field(row, "value_json")), &s) != nil {
			return nil, deploymentProblem(runledger.ErrUnknown)
		}
		if !s.Unknown {
			continue
		}
		var server, project, flow string
		if err = q.row(`select h.name,p.name,r.flow_name from execution_flow_runs r join servers h on h.id=r.execution_server_id join projects p on p.id=r.project_id where r.id=?`, s.LastRun).Scan(&server, &project, &flow); err != nil {
			return nil, err
		}
		out = append(out, object{"runId": s.LastRun, "revision": s.Revision, "key": strings.TrimPrefix(field(row, "key"), runledger.TargetPrefix), "projectName": project, "serverName": server, "flowName": flow})
	}
	return object{"items": out}, nil
}
func (q *request) reconcileDeployment() (any, error) {
	run, err := resourceParam(q, "run")
	if err != nil {
		return nil, err
	}
	b, err := q.body("note", "key", "revision")
	if err != nil {
		return nil, err
	}
	note, err := releaseNote(b, "note", true)
	if err != nil {
		return nil, err
	}
	b["note"] = note
	var v struct {
		Key      string
		Revision int64
	}
	if json.Unmarshal([]byte(encode(b)), &v) != nil || len(v.Key) != 64 || v.Revision < 1 {
		return nil, reject(400, "请重新核对目标和变更序号")
	}
	if err = runledger.Reconcile(q.Context(), q.tx, v.Key, run, v.Revision, now()); err != nil {
		return nil, deploymentProblem(err)
	}
	return object{"runId": run, "revision": v.Revision + 1}, q.audit("deployment.reconcile", "flow-run", run, b)
}
