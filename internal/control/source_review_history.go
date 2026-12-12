package control

import (
	"strings"

	"github.com/google/uuid"
)

func (q *request) sourceReviewHistory() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	service, err := resourceParam(q, "service")
	if err != nil {
		return nil, err
	}
	env, err := resourceParam(q, "environment")
	if err != nil {
		return nil, err
	}
	filters := q.URL.Query()
	repo := filters.Get("repositoryId")
	if filters.Has("repositoryId") && (len(filters["repositoryId"]) != 1 || len(repo) != 36 || uuid.Validate(repo) != nil) {
		return nil, reject(400, "仓库标识无效")
	}
	var exists bool
	err = q.row(`select exists(select 1 from services s join projects p on p.id=s.project_id join environments e on e.project_id=p.id
 where p.id=? and s.id=? and e.id=? and p.deleted_at is null and s.archived_at is null and e.archived_at is null)`, project, service, env).Scan(&exists)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, reject(404, "当前项目没有该服务和环境组合")
	}
	sha := strings.ToLower(filters.Get("commitSha"))
	if len(filters["commitSha"]) > 1 || (sha != "" && ((len(sha) != 40 && len(sha) != 64) || !approvalCommit.MatchString(sha) || strings.Trim(sha, "0") == "")) {
		return nil, reject(400, "请提供实际 Git 提交的完整 SHA")
	}
	const columns = `v.id as id,v.project_id as "projectId",v.service_id as "serviceId",v.environment_id as "environmentId",
 v.commit_sha as "commitSha",v.decision,v.reason,v.reviewed_by as "reviewedBy",u.username as reviewer,v.created_at as "createdAt",v.updated_at as "updatedAt"`
	where := " where v.project_id=? and v.service_id=? and v.environment_id=?"
	args := []any{project, service, env}
	if sha != "" {
		where += " and v.commit_sha=?"
		args = append(args, sha)
	}
	query := "select " + columns + `,v.repository_id as "repositoryId",r.name as "repositoryName" from repository_source_reviews v join users u on u.id=v.reviewed_by join repositories r on r.id=v.repository_id` + where
	if repo != "" {
		query += " and v.repository_id=?"
		args = append(args, repo)
	} else {
		query += " union all select " + columns + ",null,null from service_source_reviews v join users u on u.id=v.reviewed_by" + where
		args = append(args, args...)
	}
	rows, err := q.rows("select * from ("+query+`) as reviews order by "updatedAt" desc,id desc limit 100`, args...)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row["repositoryId"] == nil {
			delete(row, "repositoryName")
		}
	}
	return rows, nil
}
