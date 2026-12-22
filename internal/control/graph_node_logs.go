package control

import (
	"strings"

	"github.com/go-chi/chi/v5"
)

func (q *request) graphNodeLogs() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	run, err := resourceParam(q, "run")
	if err != nil {
		return nil, err
	}
	offset, err := logOffset(q.URL.Query().Get("offset"))
	if err != nil {
		return nil, err
	}
	rows, err := q.rows(`select n.log,n.status,n.started_at,n.finished_at,t.id,t.status as task_status,t.available_at,t.started_at as task_start
		from execution_node_runs n join execution_flow_runs r on n.run_id=r.id
		left join tasks t on t.id=n.task_id where r.project_id=? and r.id=? and r.deleted_at is null and n.node_id=?`, project, run, chi.URLParam(q.Request, "node"))
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "执行节点不存在")
	}
	row := rows[0]
	status := graphNodeStatus(row)
	start := row["task_start"]
	if start == nil {
		start = row["started_at"]
	}
	summary := redactLogText(field(row, "log"), nil)
	if strings.TrimSpace(summary) == "" {
		switch {
		case row["finished_at"] != nil:
			summary = "节点执行已结束。"
		case start != nil:
			summary = "节点已开始执行。"
		default:
			summary = "节点尚未开始执行。"
		}
	}
	out := object{"source": "NODE", "status": status, "startedAt": start, "finishedAt": row["finished_at"], "summary": summary}
	if task := field(row, "id"); task != "" {
		chunk, _, err := taskLogFor(q, task, "", offset)
		if err != nil {
			return nil, err
		}
		if chunk.Cleaned {
			out["cleaned"] = true
		}
		out["source"], out["content"], out["nextOffset"] = "TASK", chunk.Content, chunk.Next
	} else {
		out["content"] = ""
		if offset == 0 {
			out["content"] = summary
		}
		out["nextOffset"] = max(offset, int64(len(summary)))
	}
	return out, nil
}

// Detail and log polling must agree even when a task has advanced ahead of
// the graph worker. Terminal node decisions take precedence over task state.
func graphNodeStatus(row object) string {
	status, task := field(row, "status"), field(row, "task_status")
	if task == "" || terminalTask(status) || status == "SKIPPED" {
		return status
	}
	if task != "PENDING" {
		return task
	}
	if row["available_at"] == int64(9007199254740991) {
		return "WAITING"
	}
	return "QUEUED"
}
