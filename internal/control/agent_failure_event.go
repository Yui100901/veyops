package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Yui100901/veyops/internal/deliveryexec"
)

// A graph node has no pipeline row. Only the frozen publication can identify
// its service. Never infer an environment or service from a shared host.
func (q *request) graphFailurePayload(id, project string, payload *failurePayload) (bool, error) {
	var definition, flow, snapshot string
	g := payload.GraphCommand
	if g.Token == "" || g.Cleanup || len(payload.Targets) != 1 {
		return false, nil
	}
	err := q.row(`select v.definition_json,r.flow_id,r.inputs_json from execution_node_runs n
		join execution_flow_runs r on r.id=n.run_id join execution_graph_versions v on v.graph_id=r.graph_id and v.version=r.version
		join tasks t on t.id=n.task_id and t.created_by=r.created_by and t.project_id=r.project_id
		where n.task_id=? and n.id=? and r.id=? and r.project_id=? and r.execution_server_id=? and r.deleted_at is null
		and t.idempotency_key=?`, id, g.NodeRowID, g.RunID, project, payload.Targets[0].ID, "execution-flow:"+g.NodeRowID+":go-command-v1").Scan(&definition, &flow, &snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	def, err := parseObject(definition)
	if err != nil {
		return false, nil
	}
	input, err := parseObject(snapshot)
	if err != nil || input["commandToken"] != g.Token || at(input, "simplified", "placement", "target", "id") != payload.Targets[0].ID {
		return false, nil
	}
	p := &payload.Pipeline
	frozen := findObject(items(def["flows"]), "id", flow)
	if frozen == nil {
		return false, nil
	}
	p.ServiceID = field(frozen, "serviceId")
	if bound := field(obj(input["simplified"]), "serviceId"); bound != "" || g.ServiceID != "" {
		if bound != g.ServiceID || p.ServiceID != "" && bound != p.ServiceID {
			return false, nil
		}
		p.ServiceID = bound
	}
	if p.ServiceID == "" {
		return false, nil
	}
	p.ProjectID, p.EnvironmentID = project, deliveryexec.GraphScopeID("delivery-scope", project)
	p.Definition.BuildLocation = "TARGET"
	payload.repos = taskConversationRepos(object{"simplifiedAction": object{"plan": input["simplified"]}})
	return true, nil
}

func (q *request) loadFailurePayload(id, project, kind, raw string) (failurePayload, bool, error) {
	var p failurePayload
	if json.Unmarshal([]byte(raw), &p) != nil {
		return p, false, nil
	}
	if kind == "GRAPH_MODULE" {
		ok, err := q.graphFailurePayload(id, project, &p)
		return p, ok, err
	}
	o, err := parseObject(raw)
	if err != nil || kind != "PIPELINE" && kind != "IMAGE_REBUILD" {
		return p, false, nil
	}
	p.repos = taskConversationRepos(o)
	slices.Sort(p.repos)
	return p, p.Pipeline.ProjectID == project && p.Pipeline.ServiceID != "" && p.Pipeline.EnvironmentID != "", nil
}

// RecordAgentFailure runs in the task receipt transaction. The unique source
// task is the deduplication key for a recovery pass or duplicate completion.
func (a *API) RecordAgentFailure(ctx context.Context, tx *sql.Tx, id string, stamp int64) error {
	q := a.recoveryRequest(ctx)
	q.tx = tx
	var kind, raw, project, status string
	var service, env sql.NullString
	err := q.row(`select task_type,payload_json,project_id,status,service_id,environment_id from tasks
		where id=? and deleted_at is null and task_type in ('PIPELINE','GRAPH_MODULE','IMAGE_REBUILD')
		and project_id is not null and status in (`+failedTaskStates+`)
		and exists(select 1 from ai_failure_settings where enabled=1)`, id).Scan(&kind, &raw, &project, &status, &service, &env)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	p, ok, err := q.loadFailurePayload(id, project, kind, raw)
	if err != nil || !ok {
		return err
	}
	src := p.Pipeline
	if kind != "GRAPH_MODULE" && (src.ServiceID != service.String || src.EnvironmentID != env.String) {
		return nil
	}
	state, summary, findings := "PENDING", "等待故障诊断。", "[]"
	if slices.Contains([]string{"NEEDS_ATTENTION", "TIMED_OUT"}, status) {
		state, summary, findings = "MANUAL", "任务超时或执行结果不明，请人工核查远端状态。", encode(diagnoseFailure(status, "", false))
	}
	r, err := q.exec(`insert into ai_failure_incidents(task_id,service_id,environment_id,revision,status,summary,findings_json,created_at,updated_at)
		select ?,s.service_id,s.environment_id,s.revision,?,?,?,?,? from ai_failure_settings s
		join services v on v.id=s.service_id and v.archived_at is null join environments e on e.id=s.environment_id and e.archived_at is null
		join projects p on p.id=v.project_id and p.id=e.project_id and p.deleted_at is null
		where s.service_id=? and s.environment_id=? and s.enabled=1 and p.id=? on conflict(task_id) do nothing`,
		id, state, summary, findings, stamp, stamp, src.ServiceID, src.EnvironmentID, project)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return err
	}
	return q.audit("ai.failure.receive", "task", id, object{"manual": state == "MANUAL"})
}
