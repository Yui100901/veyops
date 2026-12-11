package control

import (
	"database/sql"
	"errors"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
)

// Field order matches the revision input used by the variable editor.
type variableScope struct {
	Kind        string `json:"kind"`
	ID          string `json:"id,omitempty"`
	Service     string `json:"serviceId,omitempty"`
	Environment string `json:"environmentId,omitempty"`
}

func (a *API) environmentConfigReads(r chi.Router) {
	const env = "environments/{env}/variables"
	const svc = "services/{service}/environments/{env}"
	for _, base := range []string{env, svc + "/variables"} {
		a.route(r, "GET", base, 200, signed, (*request).readScopedVariables)
		a.route(r, "POST", base+"/{key}/reveal", 201, admin, (*request).revealScopedVariable)
	}
	a.route(r, "GET", env+"/inherited", 200, signed, (*request).inheritedVariables)
	a.route(r, "GET", svc+"/config", 200, signed, (*request).readServiceEnvironmentConfig)
}

func (q *request) envScope() (variableScope, string, error) {
	env, svc := chi.URLParam(q.Request, "env"), chi.URLParam(q.Request, "service")
	var project string
	err := q.row("select e.project_id from environments e join projects p on p.id=e.project_id where e.id=? and e.archived_at is null and p.deleted_at is null", env).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		err = reject(404, "环境不存在")
	}
	if err != nil {
		return variableScope{}, "", err
	}
	if svc == "" {
		return variableScope{Kind: "environment", ID: env}, project, nil
	}
	var owner string
	err = q.row("select s.project_id from services s join projects p on p.id=s.project_id where s.id=? and s.archived_at is null and p.deleted_at is null", svc).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		err = reject(404, "服务不存在")
	}
	if err != nil {
		return variableScope{}, "", err
	}
	if owner != project {
		return variableScope{}, "", reject(400, "服务和环境必须属于同一项目")
	}
	return variableScope{Kind: "serviceEnvironment", Service: svc, Environment: env}, project, nil
}

func (s variableScope) variableFilter() (string, string, []any) {
	if s.Service != "" {
		return "service_environment_variables", "v.service_id=? and v.environment_id=?", []any{s.Service, s.Environment}
	}
	return "environment_variables", "v.environment_id=?", []any{s.ID}
}

func (q *request) readScopedVariables() (any, error) {
	scope, _, err := q.envScope()
	if err != nil {
		return nil, err
	}
	table, where, args := scope.variableFilter()
	rows, err := q.rows("select v.*,c.type from "+table+" v left join credentials c on c.id=v.credential_id where "+where+" order by v.key", args...)
	if err != nil {
		return nil, err
	}
	return q.scopeVariables(scope, rows), nil
}

func (q *request) inheritedVariables() (any, error) {
	scope, project, err := q.envScope()
	if err != nil {
		return nil, err
	}
	rows, err := q.rows(`select v.*,c.type from project_variables v left join credentials c on c.id=v.credential_id where v.project_id=?
		and not exists(select 1 from environment_variables e where e.environment_id=? and e.key=v.key) order by v.key`, project, scope.ID)
	if err != nil {
		return nil, err
	}
	return publicVariables(rows), nil
}

func (q *request) openVariable(envelope secrets.Envelope) (string, error) {
	values, err := q.api.Vault.Open(envelope)
	if err != nil {
		return "", err
	}
	for _, k := range []string{"value", "secret", "password", "apiKey", "token"} {
		if v, ok := values[k]; ok {
			return v, nil
		}
	}
	return "", reject(400, "凭据不含可用的变量值")
}

func (q *request) revealScopedVariable() (any, error) {
	scope, _, err := q.envScope()
	if err != nil {
		return nil, err
	}
	table, where, args := scope.variableFilter()
	key := chi.URLParam(q.Request, "key")
	var status string
	var enc secrets.Envelope
	err = q.row("select c.status,c.ciphertext,c.nonce,c.auth_tag from "+table+" v join credentials c on c.id=v.credential_id where "+where+" and v.key=? and v.is_secret=1", append(args, key)...).Scan(&status, &enc.Ciphertext, &enc.Nonce, &enc.Tag)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "敏感变量不存在")
	}
	if err != nil {
		return nil, err
	}
	if status != "ACTIVE" {
		return nil, reject(400, "凭据不存在或已禁用")
	}
	value, err := q.openVariable(enc)
	if err != nil {
		return nil, err
	}
	details := object{"key": key}
	id := scope.ID
	if scope.Service != "" {
		details["serviceId"] = scope.Service
		id = scope.Environment
	}
	return object{"value": value}, q.audit("environment.variables.reveal", "environment", id, details)
}

func (q *request) readServiceEnvironmentConfig() (any, error) {
	scope, _, err := q.envScope()
	if err != nil {
		return nil, err
	}
	rows, err := q.rows(`select id,service_id as "serviceId",environment_id as "environmentId",target_id as "targetId",execution_mode as "executionMode",
		target_selection_json,build_location as "buildLocation",artifact_type as "artifactType",deploy_method as "deployMethod",deploy_path as "deployPath",
		build_command as "buildCommand",working_directory as "workingDirectory",build_output_path as "outputPath",compose_file_path as "composeFilePath",
		start_command as "startCommand",stop_command as "stopCommand",health_check_json,release_policy_json
		from service_environment_configs where service_id=? and environment_id=?`, scope.Service, scope.Environment)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	row := rows[0]
	sel, err := parseObject(row["target_selection_json"])
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"serverIds", "groupIds", "strategy", "maxParallel", "failurePolicy"} {
		if v, ok := sel[k]; ok {
			row[k] = v
		}
	}
	row["targetSelection"] = sel
	health, err := parseObject(row["health_check_json"])
	if err != nil {
		return nil, err
	}
	row["healthCheckCommand"] = field(health, "command")
	p, err := parseObject(row["release_policy_json"])
	if err != nil {
		return nil, err
	}
	policy := object{"requireApproval": false, "requireCodeReview": false, "archivePushedImage": false, "rollbackMode": "OFF", "healthCheck": object{"attempts": 1, "intervalSeconds": 0, "timeoutSeconds": 120}}
	for k := range policy {
		if v := p[k]; v != nil {
			policy[k] = v
		}
	}
	if id := field(p, "pinnedDeploymentId"); id != "" {
		policy["pinnedDeploymentId"] = id
	}
	row["releasePolicy"] = policy
	for _, key := range []string{"target_selection_json", "health_check_json", "release_policy_json"} {
		delete(row, key)
	}
	return row, nil
}
