package control

import (
	"strings"

	"github.com/google/uuid"
)

const deploymentRecordsQuery = `select d.id,r.project_id as "projectId",r.task_id as "taskId",r.commit_sha as "sourceCommit",
	d.pipeline_run_id as "pipelineRunId",d.artifact_id as "artifactId",f.id as "graphRunId",f.version as "graphVersion",f.flow_name as "graphFlowName",
	case when f.id is not null then n.name end as "graphNodeName",d.service_id as "serviceId",d.environment_id as "environmentId",
	d.server_id as "serverId",t.server_name_snapshot as "serverName",t.host_snapshot as "serverHost",t.port_snapshot as "serverPort",
	d.status,d.release_version as "releaseVersion",d.deploy_path as "deployPath",d.compose_release_json,d.health_status as "healthStatus",
	d.previous_deployment_id as "previousDeploymentId",d.rollback_of_deployment_id as "rollbackOfDeploymentId",
	(select back.status from deployment_records back where back.rollback_of_deployment_id=d.id order by back.started_at desc,back.id desc limit 1) as "rollbackStatus",
	(select active.id from deployment_records active where active.release_scope_key=d.release_scope_key and (active.activated_at is not null or active.status='SUCCESS')
	 order by coalesce(active.activated_at,active.started_at) desc nulls last,active.id desc limit 1) as current_id,
	d.started_at as "startedAt",d.finished_at as "finishedAt",
	case when d.status='SUCCESS' and d.artifact_id is not null and d.server_id is not null and (a.pruned_at is null or a.storage_type='REGISTRY_IMAGE')
	     then d.release_snapshot_json end as rollback_snapshot
	from deployment_records d join pipeline_runs r on r.id=d.pipeline_run_id
	left join artifacts a on a.id=d.artifact_id left join task_targets t on t.id=d.task_target_id
	left join execution_node_runs n on n.task_id=r.task_id left join execution_flow_runs f on f.id=n.run_id and f.project_id=r.project_id where 1=1`

func (q *request) deploymentRecords() (any, error) {
	query := deploymentRecordsQuery
	args := []any{}
	columns := map[string]string{"projectId": "r.project_id", "recordId": "d.id", "pipelineRunId": "r.id", "taskId": "r.task_id", "serviceId": "d.service_id", "environmentId": "d.environment_id"}
	values := q.URL.Query()
	for k, vs := range values {
		if len(vs) != 1 {
			return nil, reject(400, "发布记录筛选无效")
		}
		value := vs[0]
		if k == "commit" {
			if !approvalCommit.MatchString(value) {
				return nil, reject(400, "提交前缀无效")
			}
			continue
		}
		col, ok := columns[k]
		if !ok && k != "repositoryId" {
			return nil, reject(400, "不支持的发布记录筛选")
		}
		if len(value) != 36 || uuid.Validate(value) != nil {
			return nil, reject(400, "资源标识无效")
		}
		if ok {
			query += " and " + col + "=?"
			args = append(args, value)
		}
	}
	sha, repo := strings.ToLower(values.Get("commit")), values.Get("repositoryId")
	if sha != "" || repo != "" {
		query += " and (exists(select 1 from artifact_sources src where src.artifact_id=d.artifact_id"
		if repo != "" {
			query += " and src.repository_id=?"
			args = append(args, repo)
		}
		if sha != "" {
			query += " and src.commit_sha like ?"
			args = append(args, sha+"%")
		}
		query += ")"
		if repo == "" {
			query += " or (a.source_manifest is null and r.commit_sha like ?)"
			args = append(args, sha+"%")
		}
		query += ")"
	}
	rows, err := q.rows(query+" order by d.started_at desc,d.id desc limit 200", args...)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if raw := row["compose_release_json"]; raw != nil {
			release, err := parseObject(raw)
			if err != nil {
				return nil, err
			}
			row["composeRelease"] = release
		}
		snapshot, err := parseObject(row["rollback_snapshot"])
		if err != nil {
			return nil, err
		}
		row["rollbackAvailable"] = field(snapshot, "sourceBuildTaskId") != "" && field(snapshot, "releaseKey") != ""
		row["isCurrent"] = row["current_id"] == row["id"]
		delete(row, "compose_release_json")
		delete(row, "rollback_snapshot")
		delete(row, "current_id")
	}
	return rows, nil
}
