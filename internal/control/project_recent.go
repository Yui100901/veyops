package control

import (
	"github.com/google/uuid"
)

func (q *request) projectDeployments(project, service, env string, limit int) ([]object, error) {
	query := `select d.id,r.task_id as "taskId",r.project_id as "projectId",d.service_id as "serviceId",d.environment_id as "environmentId",
		d.server_id as "serverId",d.status,d.health_status as "healthStatus",d.release_version as "releaseVersion",
		d.started_at as "startedAt",d.finished_at as "finishedAt"
		from deployment_records d join pipeline_runs r on r.id=d.pipeline_run_id where r.project_id=?`
	args := []any{project}
	if service != "" {
		query += " and d.service_id=?"
		args = append(args, service)
	}
	if env != "" {
		query += " and d.environment_id=?"
		args = append(args, env)
	}
	return q.rows(query+" order by r.created_at desc,d.id limit ?", append(args, limit)...)
}

func (q *request) recentScope() (string, string, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return "", "", err
	}
	if err = q.project(project); err != nil {
		return "", "", err
	}
	service, err := resourceParam(q, "service")
	if err != nil {
		return "", "", err
	}
	var exists bool
	err = q.row("select exists(select 1 from services where project_id=? and id=? and archived_at is null)", project, service).Scan(&exists)
	if err != nil {
		return "", "", err
	}
	if !exists {
		return "", "", reject(404, "服务不在当前项目中")
	}
	return project, service, nil
}

func (q *request) recentServiceDeployments() (any, error) {
	p, s, err := q.recentScope()
	if err != nil {
		return nil, err
	}
	env := q.URL.Query().Get("environmentId")
	if q.URL.Query().Has("environmentId") {
		if len(env) != 36 || uuid.Validate(env) != nil {
			return nil, reject(400, "环境标识无效")
		}
		var found bool
		if err = q.row("select exists(select 1 from environments where project_id=? and id=? and archived_at is null and slug<>'_veyops_graph')", p, env).Scan(&found); err != nil {
			return nil, err
		}
		if !found {
			return nil, reject(404, "环境不在当前项目中")
		}
	}
	return q.projectDeployments(p, s, env, 5)
}

func (q *request) serviceGraphRuns(project, service string, limit int) ([]object, error) {
	serviceID := "json_extract(n.dispatch_json,'$.serviceId')"
	if q.api.Database.Dialect == "postgres" {
		serviceID = "cast(n.dispatch_json as jsonb)->>'serviceId'"
	}
	filter := ""
	args := []any{project, project, project, project}
	if service != "" {
		filter = " and s.id=?"
		args = append(args, service)
	}
	return q.rows(`with linked as (
		select n.run_id,t.service_id from execution_node_runs n join tasks t on t.id=n.task_id where t.project_id=? and t.service_id is not null
		union select n.run_id,`+serviceID+` from execution_node_runs n join execution_flow_runs r on r.id=n.run_id where r.project_id=?
		and r.status in ('QUEUED','WAITING','RUNNING') and n.status in ('PENDING','WAITING','QUEUED','RUNNING')
		and n.node_type in ('BUILD','DEPLOY_ARTIFACT','ROLLBACK_ARTIFACT') and n.dispatch_json is not null
	), ranked as (
		select r.id,r.project_id,r.flow_id,r.flow_name,r.version,r.status,r.created_at,r.finished_at,s.id as service_id,
		row_number() over(partition by s.id order by r.created_at desc,r.id desc) as seq
		from linked l join services s on s.id=l.service_id join execution_flow_runs r on r.id=l.run_id
		where s.project_id=? and r.project_id=? and s.archived_at is null and s.slug<>'_veyops_artifacts' and r.deleted_at is null`+filter+`)
		select id,project_id as "projectId",flow_id as "flowId",flow_name as "flowName",version,status,created_at as "createdAt",
		finished_at as "finishedAt",service_id as "serviceId" from ranked where seq<=? order by seq,service_id`, append(args, limit)...)
}

func (q *request) recentServiceRuns() (any, error) {
	p, s, err := q.recentScope()
	if err != nil {
		return nil, err
	}
	return q.serviceGraphRuns(p, s, 5)
}

func (q *request) recentProjectRuns() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	if err = q.project(project); err != nil {
		return nil, err
	}
	rows, err := q.serviceGraphRuns(project, "", 1)
	if err != nil {
		return nil, err
	}
	out := object{}
	for _, r := range rows {
		out[field(r, "serviceId")] = r
	}
	return out, nil
}
