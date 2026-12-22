package control

import (
	"database/sql"
	"errors"
)

// Older receipts predate flow_id. Only the same trigger can supply an
// unversioned duplicate. Modern Git deliveries can share a canonical event
// across triggers, but only within the recorded flow and project.
const canonicalTriggerJoin = `
   left join execution_graph_trigger_events c on c.id=e.duplicate_of
    and (c.flow_id=e.flow_id or (c.trigger_id=e.trigger_id and c.flow_id is null and e.flow_id is null))
    and exists(select 1 from execution_graph_triggers t where t.id=c.trigger_id and t.project_id=?)`

func (q *request) graphTriggerHistory() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	if err = q.project(project); err != nil {
		return nil, err
	}
	trigger, err := resourceParam(q, "trigger")
	if err != nil {
		return nil, err
	}
	var id string
	err = q.row("select id from execution_graph_triggers where project_id=? and id=?", project, trigger).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "触发器不存在")
	}
	if err != nil {
		return nil, err
	}
	filter := " where e.trigger_id=?"
	args := []any{project, project, trigger}
	if key := q.URL.Query().Get("deliveryId"); key != "" {
		if !deliveryKey.MatchString(key) {
			return nil, reject(400, "投递或事件编号无效")
		}
		filter += " and (e.event_key=? or e.id=?)"
		args = append(args, key, key)
	}
	rows, err := q.rows(`select e.id,e.trigger_id as "triggerId",e.event_key as "eventId",e.status,r.id as "runId",r.status as "runStatus",
   e.graph_version as version,e.flow_id as "flowId",e.rule_revision as "ruleRevision",e.resolved_inputs,
   c.id as "duplicateOf",e.error,e.created_at as "createdAt",e.finished_at as "finishedAt",e.input_value
   from execution_graph_trigger_events e`+canonicalTriggerJoin+`
   left join execution_flow_runs r on r.id=coalesce(e.run_id,c.run_id) and r.project_id=? and r.deleted_at is null
   `+filter+` order by e.created_at desc,e.id desc limit 100`, args...)
	if err != nil || len(rows) == 0 {
		return rows, err
	}
	eventIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		key := field(row, "duplicateOf")
		if key == "" {
			key = field(row, "id")
		}
		eventIDs = append(eventIDs, key)
		meta, err := parseObject(row["input_value"])
		if err != nil {
			return nil, err
		}
		if meta == nil {
			meta = object{}
		}
		row["metadata"] = meta
		if row["resolved_inputs"] != nil {
			row["parameters"], err = parseObject(row["resolved_inputs"])
			if err != nil {
				return nil, err
			}
		}
		delete(row, "input_value")
		delete(row, "resolved_inputs")
	}
	links, err := q.rows(`select l.event_id,r.id as "runId",r.status,r.execution_server_id as "serverId",s.name as "serverName"
 from execution_graph_trigger_event_runs l join execution_flow_runs r on r.id=l.run_id
 left join servers s on s.id=r.execution_server_id where r.project_id=? and r.deleted_at is null and l.event_id in (`+q.listParam()+`) order by s.name,r.id`, project, encode(eventIDs))
	if err != nil {
		return nil, err
	}
	groups := map[string][]object{}
	for _, link := range links {
		key := field(link, "event_id")
		delete(link, "event_id")
		groups[key] = append(groups[key], link)
	}
	for i, row := range rows {
		if runs := groups[eventIDs[i]]; len(runs) > 0 {
			row["runs"] = runs
		}
	}
	return rows, nil
}

// Archived pipeline events have their own identifiers and never enter the graph dispatcher.
func (q *request) pipelineTriggerArchive() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	if err = q.project(project); err != nil {
		return nil, err
	}
	pipeline, err := resourceParam(q, "pipeline")
	if err != nil {
		return nil, err
	}
	var id string
	err = q.row("select id from pipelines where project_id=? and id=?", project, pipeline).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "历史流水线不存在")
	}
	if err != nil {
		return nil, err
	}
	return q.rows(`select id,pipeline_id as "pipelineId",kind,status,version,environment_id as "environmentId",
   branch,commit_sha as "commitSha",mode,task_id as "taskId",reason,scheduled_at as "scheduledAt",
   trigger_id as "triggerId",created_at as "createdAt" from pipeline_trigger_history
   where pipeline_id=? order by created_at desc,id desc limit 100`, pipeline)
}
