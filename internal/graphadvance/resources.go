package graphadvance

import (
	"context"
	"database/sql"
)

// ResourceHandler may only do transactional work. It either returns a final
// observation or a child task, created in this very transaction. Neither a
// sleeping goroutine nor a worker lease is required while waiting for a task.
type ResourceHandler func(context.Context, *sql.Tx, ResourceRequest) (ResourceResult, error)
type ResourceRequest struct {
	Project, Entry, Run, Actor, Node, Step, Task, Child string
	Version, At, Deadline                               int64
	Cancel, Expired                                     bool
	Definition, Inputs, Pin, Previous, Trigger          object
	Query, Evidence                                     object
}
type ResourceResult struct {
	Status, Message, Task string
	Output                object
}

func (run *execution) resourceStep(ctx context.Context, tx *sql.Tx, n *nodeRun, values, reads object, now int64) error {
	if run.resource == nil {
		return ErrUnsupported
	}
	def := run.route.nodes[n.key]
	previous, err := n.waitingOutput()
	if err != nil {
		return err
	}
	start := n.started
	if !start.Valid {
		start = millis(now)
	}
	deadline := run.deadline()
	if n.kind == "RESOURCE_ACTION" || n.kind == "FLOW_CALL" {
		cfg := obj(def["resourceAction"])
		if n.kind == "FLOW_CALL" {
			cfg = obj(run.resources[n.key])
		}
		timeout := seconds(cfg["timeoutSeconds"], 604800)
		if timeout == 0 {
			return ErrUnsupported
		}
		end := start.Int64 + timeout*1000
		if deadline == 0 || deadline > end {
			deadline = end
		}
	}
	req := ResourceRequest{Project: run.project, Entry: run.flow, Run: run.id, Actor: run.owner, Node: n.key, Step: n.id, Task: n.task.String, Child: n.child.String,
		Version: run.version, At: now, Deadline: deadline, Cancel: run.status == "CANCEL_REQUESTED", Expired: run.timedOut || deadline > 0 && deadline <= now && run.status != "CANCEL_REQUESTED",
		Definition: def, Inputs: values, Pin: obj(run.resources[n.key]), Previous: previous, Trigger: run.trigger}
	if source := text(obj(def["resourceSignal"])["queryId"]); source != "" {
		producer := run.nodes[source]
		if producer == nil || producer.status != "SUCCESS" || run.route.steps[source].Editor != "QUERY" {
			return n.write(ctx, tx, "FAILED", "上游查询未执行，不能发送通知。", nil, start, millis(now), nil)
		}
		req.Query = run.route.nodes[source]
		req.Evidence, err = producer.waitingOutput()
		if err != nil {
			return err
		}
	}
	result, err := run.resource(ctx, tx, req)
	if err != nil {
		return err
	}
	if result.Output == nil {
		result.Output = object{}
	}
	if n.kind == "FLOW_CALL" && n.status == "WAITING" {
		if result.Status == "WAITING" {
			return nil
		}
		reads = obj(previous["_reads"])
	}
	if n.task.Valid {
		if result.Task != n.task.String || previous["taskId"] != result.Task {
			return ErrUnsupported
		}
		if result.Status == "WAITING" {
			return nil
		}
		reads = obj(previous["_reads"])
	}
	if len(reads) > 0 {
		result.Output["_reads"] = reads
	}
	if result.Status == "WAITING" {
		if n.kind == "FLOW_CALL" {
			child := text(result.Output["childRunId"])
			if child == "" && text(result.Output["approvalId"]) == "" {
				return ErrUnsupported
			}
			if child != "" {
				n.child = sql.NullString{String: child, Valid: true}
				run.dispatched = true
			}
			return n.write(ctx, tx, "WAITING", result.Message, result.Output, start, sql.NullInt64{}, nil)
		}
		if n.kind != "RESOURCE_ACTION" || result.Task == "" {
			return ErrUnsupported
		}
		var linked string
		if err = tx.QueryRowContext(ctx, "update execution_node_runs set task_id=$1 where id=$2 and task_id is null and status='PENDING' returning task_id", result.Task, n.id).Scan(&linked); err != nil {
			return err
		}
		n.task = sql.NullString{String: linked, Valid: true}
		run.dispatched = true
		result.Output["taskId"] = linked
		return n.write(ctx, tx, "WAITING", result.Message, result.Output, start, sql.NullInt64{}, nil)
	}
	if !terminal(result.Status) {
		return ErrUnsupported
	}
	return n.write(ctx, tx, result.Status, result.Message, result.Output, start, millis(now), nil)
}
