package control

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

var approvalCommit = regexp.MustCompile("^[a-fA-F0-9]{1,64}$")

func (q *request) pendingReleaseApprovals() (any, error) {
	query := `select t.id,t.name,t.project_id as "projectId",t.service_id as "serviceId",t.environment_id as "environmentId",
	t.created_at as "createdAt",t.payload_json as payload from tasks t left join pipeline_runs r on r.task_id=t.id
	where t.task_type='PIPELINE' and t.status='PENDING' and t.available_at=9007199254740991`
	var args []any
	columns := map[string]string{"recordId": "t.id", "taskId": "t.id", "projectId": "t.project_id", "serviceId": "t.service_id", "environmentId": "t.environment_id", "pipelineRunId": "r.id"}
	for key, values := range q.URL.Query() {
		if len(values) != 1 {
			return nil, reject(400, "发布审核列表筛选无效")
		}
		value := values[0]
		if key == "commit" {
			if !approvalCommit.MatchString(value) {
				return nil, reject(400, "提交前缀无效")
			}
			query += " and lower(r.commit_sha) like ?"
			args = append(args, strings.ToLower(value)+"%")
			continue
		}
		column, ok := columns[key]
		// The shared delivery DTO also accepts repositoryId. The approval list
		// only exposes the scope frozen on the pending task.
		if !ok && key != "repositoryId" {
			return nil, reject(400, "不支持的发布审核列表筛选")
		}
		if len(value) != 36 || uuid.Validate(value) != nil {
			return nil, reject(400, "资源标识无效")
		}
		if ok {
			query += " and " + column + "=?"
			args = append(args, value)
		}
	}
	rows, err := q.rows(query+" order by t.created_at,t.id limit 200", args...)
	if err != nil {
		return nil, err
	}
	type ref struct{ ID string }
	for _, r := range rows {
		var snapshot struct {
			Targets  []ref
			Pipeline struct {
				CommitSha, RollbackOfDeploymentID *string
				DeploymentArtifacts               []ref
				ReleasePolicy                     struct{ RequireCodeReview bool }
			}
		}
		if err := json.Unmarshal([]byte(field(r, "payload")), &snapshot); err != nil {
			return nil, err
		}
		delete(r, "payload")
		serverIDs, artifactIDs := make([]string, 0, len(snapshot.Targets)), make([]string, 0, len(snapshot.Pipeline.DeploymentArtifacts))
		for _, target := range snapshot.Targets {
			serverIDs = append(serverIDs, target.ID)
		}
		for _, artifact := range snapshot.Pipeline.DeploymentArtifacts {
			artifactIDs = append(artifactIDs, artifact.ID)
		}
		r["serverIds"] = serverIDs
		r["artifactIds"] = artifactIDs
		r["commitSha"] = snapshot.Pipeline.CommitSha
		r["requireCodeReview"] = snapshot.Pipeline.ReleasePolicy.RequireCodeReview
		r["rollbackOfDeploymentId"] = snapshot.Pipeline.RollbackOfDeploymentID
	}
	return rows, nil
}
