package flowruntime

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Bind one parameter for each occurrence so both Kysely drivers can execute the
// same statement on the transaction that already checked the rule and actor.
func parameterize(query, dialect string) string {
	if dialect != "postgres" {
		return query
	}
	i := 0
	var b strings.Builder
	for _, c := range query {
		if c == '?' {
			i++
			fmt.Fprintf(&b, "$%d", i)
		} else {
			b.WriteRune(c)
		}
	}
	return b.String()
}

type visits struct {
	Kind string   `json:"kind"`
	IDs  []string `json:"ids"`
}
type read struct {
	SQL    string `json:"sql"`
	Params []any  `json:"params"`
}
type response struct {
	IDs  []string
	Done bool
}

func exchange(in *bufio.Scanner, out *json.Encoder, msg any) (response, error) {
	var r response
	if e := out.Encode(msg); e != nil {
		return r, e
	}
	if !in.Scan() {
		return r, errors.New("触发器调度已中断")
	}
	if e := json.Unmarshal(in.Bytes(), &r); e != nil {
		return r, e
	}
	return r, nil
}

// The pump scans and dispatches in phases. The bridge performs provider IO and
// authorization, then acknowledges after its database transaction has finished.
func pump(in *bufio.Scanner, out *json.Encoder, dialect string, now int64) error {
	const batch = 50
	for _, kind := range []string{"cron", "upstream", "pending"} {
		cursor := ""
		for {
			var sql string
			params := []any{}
			switch kind {
			case "cron":
				sql = "SELECT id FROM execution_graph_triggers WHERE kind='CRON' AND enabled=1 AND next_at<=? ORDER BY next_at,id LIMIT 50"
				params = []any{now}
			case "upstream":
				sql = "SELECT id FROM execution_graph_triggers WHERE kind='UPSTREAM' AND enabled=1 AND id>? ORDER BY id LIMIT 50"
				params = []any{cursor}
			case "pending":
				sql = "SELECT id FROM execution_graph_trigger_events WHERE status='PENDING' ORDER BY created_at,id LIMIT 50"
			}
			r, e := exchange(in, out, struct {
				Read read `json:"read"`
			}{read{parameterize(sql, dialect), params}})
			if e != nil {
				return e
			}
			if r.IDs == nil || len(r.IDs) > batch {
				return errors.New("触发器查询回执无效")
			}
			if len(r.IDs) > 0 {
				v, e := exchange(in, out, struct {
					Visit visits `json:"visit"`
				}{visits{kind, r.IDs}})
				if e != nil {
					return e
				}
				if !v.Done {
					return errors.New("触发器分派已中断")
				}
			}
			if kind != "upstream" || len(r.IDs) < batch {
				break
			}
			next := r.IDs[len(r.IDs)-1]
			if next == cursor {
				return errors.New("触发器游标未推进")
			}
			cursor = next
		}
	}
	return nil
}

// Root project runs are eligible once per rule, in completion order. Ignore
// child runs and graph versions owned by an operations plan.
func upstreamCandidates(dialect, result string) string { return UpstreamCandidates(dialect, result) }

// UpstreamCandidates selects completed root runs that have no event for this rule.
func UpstreamCandidates(dialect, result string) string {
	const failed = "'FAILED','PARTIAL_FAILED','TIMED_OUT','NEEDS_ATTENTION'"
	statuses := "'SUCCESS','CANCELLED'," + failed
	switch result {
	case "SUCCESS":
		statuses = "'SUCCESS'"
	case "FAILED":
		statuses = failed
	}
	return parameterize(`SELECT r.id,r.status,r.version FROM execution_flow_runs r
JOIN execution_graph_versions v ON v.graph_id=r.graph_id AND v.version=r.version
WHERE r.project_id=? AND r.flow_id=? AND r.parent_run_id IS NULL
AND v.operation_plan_version_id IS NULL AND r.deleted_at IS NULL AND r.finished_at>=?
AND r.status IN (`+statuses+`) AND NOT EXISTS (
SELECT 1 FROM execution_graph_trigger_events e WHERE e.trigger_id=? AND e.event_key=r.id)
ORDER BY r.finished_at,r.id LIMIT 50`, dialect)
}

func triggerWrite(tx transaction, dialect, op string, poll bool) (bool, error) {
	var c command
	switch op {
	case "slot":
		set := "next_at=?"
		keys := []string{"next"}
		if poll {
			set += ",source_checked_at=?,source_error=?"
			keys = append(keys, "now", "error")
		}
		c = command{"UPDATE execution_graph_triggers SET " + set + " WHERE id=? AND enabled=1 AND version=? AND flow_id=? AND config_json=? AND next_at=?", append(keys, "id", "version", "flow", "config", "prior")}
	case "checkpoint":
		c = command{`UPDATE execution_graph_trigger_events SET status='QUEUED',run_id=?,finished_at=?,resolved_inputs=?
WHERE id=? AND trigger_id=? AND status='PENDING'`, []string{"run", "now", "inputs", "id", "rule"}}
	case "event":
		cols := []string{"id", "trigger_id", "event_key", "request_hash", "input_value", "graph_version", "flow_id", "rule_revision", "status", "error", "run_id", "duplicate_of", "created_at", "finished_at"}
		c = command{"INSERT INTO execution_graph_trigger_events(" + strings.Join(cols, ",") + ") VALUES (" + strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",") + ") ON CONFLICT(trigger_id,event_key) DO NOTHING", cols}
	default:
		return false, errors.New("未知触发器事务")
	}
	c.SQL = parameterize(c.SQL, dialect)
	n, e := tx(c)
	return n == 1, e
}
