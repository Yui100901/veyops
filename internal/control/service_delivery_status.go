package control

import (
	"encoding/json"
	"sort"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// Rank release attempts by their start and active versions by their activation.
// A rollback can add a second record for one target task; it changes the active
// release without erasing the failure that triggered it.
const deliveryColumns = "id,record_id,target_id,task_id,env_id,server_id,status,health,observed,activated,started,finished,queued,server_name,scope_key,summary"

const deliveryHeads = `
with svc as (
  select s.id,s.project_id,cast(? as text) as environment_filter from services s join projects p on p.id=s.project_id
  where p.id=? and s.id=? and p.deleted_at is null and s.archived_at is null
), records as (
  select d.id, d.id record_id,d.task_target_id target_id,r.task_id,d.environment_id env_id,d.server_id,
    d.status,d.health_status health,d.health_observed_at observed,d.activated_at activated,
    d.started_at started,d.finished_at finished,r.created_at queued,coalesce(s.name,t.server_name_snapshot) server_name,
    coalesce(d.release_scope_key,d.environment_id) scope_key,t.error_summary summary,
    t.release_scope_key target_scope,t.started_at target_started
  from svc join deployment_records d on d.service_id=svc.id
    join pipeline_runs r on r.id=d.pipeline_run_id and r.project_id=svc.project_id
    left join servers s on s.id=d.server_id left join task_targets t on t.id=d.task_target_id
  where d.server_id is not null and (svc.environment_filter='' or d.environment_id=svc.environment_filter)
), primary_records as (
  select record_id,target_id,scope_key,health,observed,activated,
    row_number() over(partition by target_id,scope_key order by coalesce(started,queued),id) seq
  from records where scope_key=target_scope
), attempts as (
  select t.id,p.record_id,t.id target_id,t.task_id,r.environment_id env_id,t.server_id,t.status,
    p.health,p.observed,p.activated,t.started_at started,t.finished_at finished,task.created_at queued,
    coalesce(s.name,t.server_name_snapshot) server_name,t.release_scope_key scope_key,t.error_summary summary
  from svc join pipeline_runs r on r.service_id=svc.id and r.project_id=svc.project_id
    join tasks task on task.id=r.task_id join task_targets t on t.task_id=task.id
    left join servers s on s.id=t.server_id
    left join primary_records p on p.target_id=t.id and p.scope_key=t.release_scope_key and p.seq=1
  where (svc.environment_filter='' or r.environment_id=svc.environment_filter) and t.server_id is not null and t.release_scope_key is not null and t.started_at is not null
  union all select ` + deliveryColumns + ` from records
    where target_scope is null or target_started is null or target_scope<>scope_key
), ranked as (
  select ` + deliveryColumns + `,'latestAttempt' kind,
    row_number() over(partition by server_id,scope_key order by coalesce(started,queued) desc,queued desc,id desc) seq from attempts
  union all select ` + deliveryColumns + `,'current' kind,
    row_number() over(partition by server_id,scope_key order by coalesce(activated,started,queued) desc,queued desc,id desc) seq from records
    where activated is not null or (target_scope is null and status='SUCCESS')
)`

const deliveryStatusQuery = deliveryHeads + `
select h.id,h.kind,h.record_id as "deploymentRecordId",h.target_id as "taskTargetId",h.task_id as "releaseTaskId",
  h.env_id as "environmentId",env.name as "environmentName",h.server_id as "serverId",h.server_name as "serverName",
  h.status,h.health as "healthStatus",h.observed as "healthObservedAt",h.activated as "activatedAt",
  coalesce(h.started,h.queued) as "startedAt",h.finished as "finishedAt",h.scope_key as "scopeKey",h.summary,
  d.release_version as "releaseVersion",b.task_id as "buildTaskId",a.graph_run_id as "buildRunId",
  a.id as "artifactInstanceId",coalesce(a.logical_artifact_id,a.id) as "artifactId",
  coalesce(def.name,a.artifact_name) as "artifactName",coalesce(a.source_commit,r.commit_sha) as "commitSha",
  n.run_id as "releaseRunId",n.node_id as "releaseNodeId",src.repository_id as "repositoryId",
  repo.name as "repositoryName",src.git_ref as ref,src.commit_sha as "sourceSha"
from svc left join ranked h on h.seq=1
left join deployment_records d on d.id=h.record_id
left join pipeline_runs r on r.id=d.pipeline_run_id
left join artifacts a on a.id=d.artifact_id and a.project_id=svc.project_id
left join project_artifact_definitions def on def.id=a.artifact_definition_id and def.project_id=svc.project_id
left join pipeline_runs b on b.id=a.pipeline_run_id and b.project_id=svc.project_id
left join environments env on env.id=h.env_id and env.project_id=svc.project_id
left join execution_node_runs n on n.task_id=h.task_id
left join artifact_sources src on src.artifact_id=a.id
left join repositories repo on repo.id=src.repository_id and repo.project_id=svc.project_id
order by h.server_name,h.scope_key,h.server_id,h.kind,src.position`

func deliveryStatusDetail(row object) object {
	head := object{"phase": "PREPARE", "errorSummary": nil, "sources": []object{}}
	for _, k := range []string{"id", "deploymentRecordId", "taskTargetId", "releaseTaskId", "environmentId", "environmentName", "status", "healthStatus", "healthObservedAt", "activatedAt", "startedAt", "finishedAt"} {
		head[k] = row[k]
	}
	if row["deploymentRecordId"] != nil {
		head["phase"] = "RELEASE"
		for _, k := range []string{"releaseVersion", "buildTaskId", "buildRunId", "artifactInstanceId", "artifactId", "artifactName", "commitSha"} {
			head[k] = row[k]
		}
	}
	if row["releaseRunId"] != nil {
		head["releaseRunId"] = row["releaseRunId"]
		head["releaseNodeId"] = row["releaseNodeId"]
	}
	if summary := field(row, "summary"); field(row, "kind") == "latestAttempt" && summary != "" {
		redacted := []rune(cleanLogMessage(summary, nil))
		head["errorSummary"] = string(redacted[:min(len(redacted), 1000)])
	}
	return head
}

func (q *request) serviceDeliveryStatus() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	service, err := resourceParam(q, "service")
	if err != nil {
		return nil, err
	}
	rows, err := q.rows(deliveryStatusQuery, "", project, service)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "项目服务不存在或已归档")
	}
	out := []object{}
	type key struct{ server, scope string }
	targets := map[key]object{}
	for _, r := range rows {
		if r["id"] == nil {
			continue
		}
		k := key{field(r, "serverId"), field(r, "scopeKey")}
		entry := targets[k]
		if entry == nil {
			entry = object{"serviceId": service, "serverId": k.server, "scopeKey": k.scope, "current": nil}
			var scope []any
			if json.Unmarshal([]byte(k.scope), &scope) == nil && len(scope) >= 5 {
				method, ok := scope[3].(string)
				location, isString := scope[4].(string)
				if ok && isString && (method == "FILE" || method == "COMPOSE") {
					entry["method"] = method
					entry["location"] = location
				}
			}
			targets[k] = entry
		}
		kind := field(r, "kind")
		status, ok := entry[kind].(object)
		if !ok {
			status = deliveryStatusDetail(r)
			entry[kind] = status
			if kind == "latestAttempt" {
				entry["serverName"] = r["serverName"]
				entry["environmentId"] = r["environmentId"]
				out = append(out, entry)
			}
		}
		if r["repositoryId"] != nil {
			status["sources"] = append(status["sources"].([]object), object{"repositoryId": r["repositoryId"], "repositoryName": r["repositoryName"], "commitSha": r["sourceSha"], "ref": r["ref"]})
		}
	}
	order := collate.New(language.AmericanEnglish)
	sort.SliceStable(out, func(i, j int) bool {
		if names := order.CompareString(field(out[i], "serverName"), field(out[j], "serverName")); names != 0 {
			return names < 0
		}
		return order.CompareString(field(out[i], "scopeKey"), field(out[j], "scopeKey")) < 0
	})
	return out, nil
}
