package control

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
)

type operationSubmission struct {
	kind, name                                                   string
	project, environment, service, target, version, confirmation any
	payload                                                      object
	targets                                                      []sshTarget
}

// The caller owns the transaction that verifies the preview and writes the audit.
// The server-row lock and monotonically increasing timestamp are shared with both
// the Nest queue and flow submissions; always acquire multiple rows in ID order.
func (q *request) enqueueOperation(in operationSubmission) (string, error) {
	if !q.api.Plan.Allows("task", in.kind) {
		return "", reject(409, "该任务所属模块未启用")
	}
	if len(in.targets) == 0 && in.kind != "IMAGE_REBUILD" {
		return "", reject(400, "请选择至少一台服务器")
	}
	// Check actual resolved targets for all command and plan paths, including
	// group selections, Agent confirmations and retries of earlier tasks.
	if in.kind == "COMMAND" || in.kind == "OPERATION_PLAN" {
		if err := q.checkOperationTargets(in.targets); err != nil {
			return "", err
		}
	}
	id, t := uuid.NewString(), now()
	in.payload["targets"] = in.targets
	key := time.UnixMilli(t).UTC().Format("logs/2006/01/") + id + ".log"
	_, err := q.exec("insert into tasks(id,task_type,name,created_by,operation_plan_version_id,project_id,environment_id,service_id,target_id,idempotency_key,payload_json,created_at,updated_at,available_at,log_file_key) values(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)", id, in.kind, in.name, q.user.ID, in.version, in.project, in.environment, in.service, in.target, in.confirmation, encode(in.payload), t, t, t, key)
	if err != nil {
		return "", err
	}
	ordered := slices.Clone(in.targets)
	slices.SortFunc(ordered, func(a, b sshTarget) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	for _, h := range ordered {
		if _, err = q.exec("update servers set id=id where id=?", h.ID); err != nil {
			return "", err
		}
		var flow, target int64
		err = q.row("select (select coalesce(max(created_at),0) from execution_flow_runs where execution_server_id=?),(select coalesce(max(execution_queued_at),0) from task_targets where server_id=?)", h.ID, h.ID).Scan(&flow, &target)
		if err != nil {
			return "", err
		}
		_, err = q.exec("insert into task_targets(id,task_id,server_id,execution_queued_at,server_name_snapshot,host_snapshot,port_snapshot,username_snapshot,credential_id_snapshot,fingerprint_snapshot) values(?,?,?,?,?,?,?,?,?,?)", uuid.NewString(), id, h.ID, max(now(), flow+1, target+1), h.Name, h.Host, h.Port, h.Username, h.CredentialID, h.Fingerprint)
		if err != nil {
			return "", err
		}
	}
	q.enqueuedTask = true
	return id, nil
}

func (q *request) operationDefaults(s selectedHosts) (object, any, any, error) {
	var project, env any
	if s.Saved == "" && len(s.ServerIDs)+len(s.GroupIDs)+len(s.Tags)+len(s.DeploymentIDs) == 0 {
		projects, envs := distinct(s.ProjectIDs), distinct(s.EnvironmentIDs)
		if len(projects) == 1 && len(envs) == 0 {
			project = projects[0]
		}
		if len(envs) == 1 && len(projects) == 0 {
			var p string
			if err := q.row("select project_id from environments where id=?", envs[0]).Scan(&p); err != nil {
				return nil, nil, nil, err
			}
			project, env = p, envs[0]
		}
	}
	settings := maps.Clone(defaults)
	system, err := q.settings(systemKey)
	if err != nil {
		return nil, nil, nil, err
	}
	maps.Copy(settings, system)
	if p, ok := project.(string); ok {
		over, err := q.settings("project:" + p + ":execution-defaults")
		if err != nil {
			return nil, nil, nil, err
		}
		maps.Copy(settings, over)
	}
	return settings, project, env, nil
}

const operationColumns = `id,task_type as type,name,status,created_by as "createdBy",project_id as "projectId",service_id as "serviceId",environment_id as "environmentId",created_at as "createdAt",started_at as "startedAt",finished_at as "finishedAt",error_summary as "errorSummary",operation_plan_version_id as "operationPlanVersionId",result_json,payload_json,lease_owner`

func operationView(row object, detail bool) (object, error) {
	var p object
	if err := json.Unmarshal([]byte(field(row, "payload_json")), &p); err != nil {
		return nil, err
	}
	return presentOperation(row, p, detail)
}

func presentOperation(row, p object, detail bool) (object, error) {
	var result any
	if raw := field(row, "result_json"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			return nil, err
		}
	}
	row["result"] = result
	row["commandTemplate"] = p["commandTemplate"]
	row["retryOf"] = p["retryOf"]
	if p["sourceTaskId"] != nil {
		row["sourceTaskId"] = p["sourceTaskId"]
	}
	if p["interactive"] == true {
		row["interactive"] = true
	}
	if run := at(p, "simplifiedAction", "runId"); row["projectId"] != nil && run != nil {
		row["flowRunId"] = run
		row["flowNodeId"] = at(p, "simplifiedAction", "nodeId")
	}
	if detail {
		if row["type"] == "COMMAND" && reusableCommand(p) != "" {
			row["canReuseCommand"] = true
		}
		if terminalTask(field(row, "status")) && row["lease_owner"] == nil && p["simplifiedAction"] == nil && at(p, "pipeline", "graph") == nil {
			row["canDelete"] = true
		}
	}
	for _, k := range []string{"result_json", "payload_json", "lease_owner"} {
		delete(row, k)
	}
	return row, nil
}

func (q *request) operationResult(id string) (object, error) {
	rows, err := q.rows("select "+operationColumns+" from tasks where id=? and deleted_at is null", id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "任务不存在")
	}
	return operationView(rows[0], true)
}
