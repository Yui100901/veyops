package control

import (
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Yui100901/veyops/internal/runledger"
)

func (q *request) scheduleEntry(in graphStart, p *controlRunPlan, run string, t int64) error {
	cfg := obj(at(p.snapshot, "simplified", "scheduling"))
	mode, scope := field(cfg, "mode"), field(cfg, "scope")
	if mode == "" || mode == "PARALLEL" {
		return nil
	}
	if scope == "" {
		scope = "FLOW"
	}
	submission := in.submission
	if submission == "" {
		submission = run
	}
	number, numberOK := p.snapshot["runNumber"].(int64)
	source, sourceOK := p.snapshot["sourceOrder"].(int64)
	if !numberOK || !sourceOK {
		return controlRunUnavailable()
	}
	s := runledger.Entry{SourceOrder: source, Mode: mode, Scope: scope, Number: number, Submission: submission,
		Group: entryGroup(in.project, in.flowID, scope, field(p.snapshot, "sourceRef"), p.server)}
	if scene := field(obj(at(p.snapshot, "simplified", "scene")), "id"); scene != "" {
		s.Group = runledger.Hash([]any{s.Group, "SCENE", scene})
	}
	late := s.SourceOrder == 0
	changed, err := s.Enqueue(q.Context(), q.tx, run, t, late)
	if err != nil {
		return err
	}
	for id, outcome := range changed {
		if err = q.audit("execution-flow.replace", "flow-run", id, object{"by": outcome.By, "reason": outcome.Reason, "status": outcome.Status}); err != nil {
			return err
		}
	}
	if s.WaitFor != "" {
		if err = q.audit("execution-flow.wait", "flow-run", run, object{"waitFor": s.WaitFor, "mode": mode, "reason": s.Reason}); err != nil {
			return err
		}
	}
	p.snapshot["entrySchedule"] = s
	return nil
}

func (q *request) entryReceipt(result, snapshot object, id string) error {
	schedule := obj(snapshot["entrySchedule"])
	if schedule == nil {
		return nil
	}
	v := selectFields(schedule, "scope", "mode", "reason", "waitFor")
	var raw string
	err := q.row("select value_json from system_settings where key=?", runledger.ReplacementPrefix+id).Scan(&raw)
	if err == nil {
		var outcome runledger.Replacement
		if err = json.Unmarshal([]byte(raw), &outcome); err != nil {
			return err
		}
		if result["status"] != "CANCEL_REQUESTED" && result["status"] != "CANCELLED" {
			outcome.Reason = "取消未能确认，请核对运行结果"
			outcome.Status = "CANCEL_UNCONFIRMED"
		}
		v["replacement"] = outcome
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	result["schedule"] = v
	return nil
}

func entryGroup(project, flow, scope, ref, server string) string {
	group := []any{project, flow}
	if scope == "REF" || scope == "REF_TARGET" {
		group = append(group, ref)
	}
	if scope == "TARGET" || scope == "REF_TARGET" {
		group = append(group, server)
	}
	return runledger.Hash(group)
}
