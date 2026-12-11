package control

import (
	"database/sql"
	"errors"

	"github.com/google/uuid"
)

const graphRunColumns = `r.id, r.project_id as "projectId", r.graph_id as "graphId",
	r.version, r.flow_id as "flowId", r.flow_name as "flowName", r.created_by as "createdBy",
	r.created_at as "createdAt", r.finished_at as "finishedAt", r.status, r.task_id as "taskId",
	r.parent_run_id as "parentRunId", m.batch_id as "batchId",
	coalesce(r.trigger_type, case when r.parent_run_id is null then 'MANUAL' else 'FLOW_CALL' end) as "triggerType"`

func (q *request) graphRunHistory() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	if err := q.project(project); err != nil {
		return nil, err
	}
	query := "select " + graphRunColumns + ` from execution_flow_runs r
		join execution_graph_versions v on v.graph_id=r.graph_id and v.version=r.version
		left join release_batch_members m on m.run_id=r.id
		where r.project_id=? and r.deleted_at is null and v.operation_plan_version_id is null`
	args := []any{project}
	if q.URL.Query().Has("before") {
		cursor := q.URL.Query().Get("before")
		if _, err := uuid.Parse(cursor); err != nil || len(cursor) != 36 {
			return nil, reject(400, "执行记录游标无效")
		}
		// A run archived between page reads still defines a valid position.
		var createdAt int64
		err := q.row("select created_at from execution_flow_runs where project_id=? and id=?", project, cursor).Scan(&createdAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(404, "执行记录游标不存在")
		}
		if err != nil {
			return nil, err
		}
		query += " and (r.created_at,r.id) < (?,?)"
		args = append(args, createdAt, cursor)
	}
	return q.rows(query+" order by r.created_at desc,r.id desc limit 100", args...)
}

func (q *request) graphReleaseBatch() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	batch, err := resourceParam(q, "batch")
	if err != nil {
		return nil, err
	}
	if err := q.project(project); err != nil {
		return nil, err
	}
	var createdAt int64
	err = q.row("select created_at from release_batches where project_id=? and id=?", project, batch).Scan(&createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "发布批次不存在")
	}
	if err != nil {
		return nil, err
	}
	members, err := q.rows("select "+graphRunColumns+`, m.server_id as "serverId", s.name as "serverName",
		m.attempt, m.previous_id as "previousId", r.inputs_json
		from release_batch_members m join execution_flow_runs r on r.id=m.run_id
		left join servers s on s.id=m.server_id
		where m.batch_id=? and r.project_id=? and r.deleted_at is null order by m.server_id,m.attempt`, batch, project)
	if err != nil {
		return nil, err
	}
	outputs, err := q.rows(`select a.id,a.artifact_name as name,a.graph_run_id as "runId"
		from release_batch_members m join artifacts a on a.graph_run_id=m.run_id
		where m.batch_id=? and a.project_id=? order by a.created_at,a.id`, batch, project)
	if err != nil {
		return nil, err
	}
	byRun := make(map[string][]object)
	for _, output := range outputs {
		run := field(output, "runId")
		byRun[run] = append(byRun[run], output)
	}
	for _, row := range members {
		snapshot, err := parseObject(row["inputs_json"])
		if err != nil {
			return nil, err
		}
		delete(row, "inputs_json")
		row["commits"], row["inputs"] = batchProvenance(obj(snapshot["simplified"]))
		produced := byRun[field(row, "id")]
		if produced == nil {
			produced = []object{}
		}
		row["outputs"] = produced
	}
	return object{"id": batch, "createdAt": createdAt, "members": members}, nil
}

// Only the frozen commit and artifact references belong on a batch card.
func batchProvenance(flow object) ([]string, []object) {
	commits, inputs := []string{}, []object{}
	workspace := obj(flow["workspaceSource"])
	if workspace != nil {
		inputs = append(inputs, object{"id": workspace["artifactId"], "name": "历史工作区", "sourceRunId": workspace["runId"]})
	}
	if sources := items(workspace["sources"]); sources != nil {
		for _, source := range sources {
			commits = append(commits, field(obj(source), "commitSha"))
		}
	} else {
		for _, source := range items(flow["sources"]) {
			commits = append(commits, field(obj(obj(source)["source"]), "commitSha"))
		}
	}
	for _, entry := range items(flow["artifactInputs"]) {
		artifact := obj(entry)
		if field(artifact, "artifactId") != "" {
			inputs = append(inputs, object{"id": artifact["artifactId"], "name": artifact["name"], "sourceRunId": artifact["sourceRunId"]})
		}
	}
	return commits, inputs
}
