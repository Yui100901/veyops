package control

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// These backing identities are also used by the graph's build and artifact handlers.
func deliveryIdentity(parts ...any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(parts); err != nil {
		panic(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(bytes.TrimSuffix(b.Bytes(), []byte{10})))
	return digest[:8] + "-" + digest[8:12] + "-8" + digest[13:16] + "-a" + digest[17:20] + "-" + digest[20:32]
}

func (q *request) confirmImageRebuild() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	run, err := resourceParam(q, "preview")
	if err != nil {
		return nil, err
	}
	body, err := q.body("acceptBuildArgChanges")
	if err != nil {
		return nil, err
	}
	accepted, ok := body["acceptBuildArgChanges"].(bool)
	if _, present := body["acceptBuildArgChanges"]; present && !ok {
		return nil, reject(400, "参数变更确认必须为布尔值")
	}
	if err := q.graphLock(); err != nil {
		return nil, err
	}
	if err := q.project(project); err != nil {
		return nil, err
	}
	key := "image-rebuild:" + run
	// The preview cache expires. The task is the durable receipt for this user.
	var task string
	err = q.row("select id from tasks where idempotency_key=? and task_type='IMAGE_REBUILD' and project_id=? and created_by=? and deleted_at is null", key, project, q.user.ID).Scan(&task)
	if err == nil {
		return object{"taskId": task}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var owner, raw string
	var expires int64
	var prior sql.NullString
	err = q.row("select user_id,expires_at,plan_json,task_id from image_rebuild_previews where project_id=? and id=?", project, run).Scan(&owner, &expires, &raw, &prior)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "重建预览不存在或已过期")
	}
	if err != nil {
		return nil, err
	}
	if owner != q.user.ID {
		return nil, reject(403, "请使用本人创建的预览")
	}
	if prior.Valid {
		return nil, reject(409, "本次重建任务已移除，请重新预览")
	}
	if expires <= now() {
		return nil, reject(409, "重建预览已过期")
	}
	plan, err := parseObject(raw)
	if err != nil {
		return nil, err
	}
	if plan["projectId"] != project || plan["runId"] != run || obj(plan["recipe"]) == nil {
		return nil, reject(409, "重建预览与项目或运行不匹配")
	}
	if len(items(plan["buildArgChanges"])) > 0 && !accepted {
		return nil, reject(409, "请先确认预览中的构建参数变更")
	}
	recipe := obj(plan["recipe"])
	if err := q.checkRebuildPins(project, recipe["buildArgs"]); err != nil {
		return nil, err
	}
	targets := []sshTarget{}
	if host := field(plan, "serverId"); host != "" {
		targets, err = q.sshTargets([]string{host})
		if err != nil {
			return nil, err
		}
	}
	task, err = q.queueImageRebuild(project, run, key, plan, targets)
	if err != nil {
		return nil, err
	}
	if _, err = q.exec("update image_rebuild_previews set task_id=? where id=?", task, run); err != nil {
		return nil, err
	}
	if err = q.audit("image.rebuild.start", "task", task, object{"project": project, "source": plan["artifactId"], "oldId": plan["oldImageId"], "runId": run, "contextSha": plan["contextSha"]}); err != nil {
		return nil, err
	}
	return object{"taskId": task}, nil
}

// The worker resolves public values again immediately before the Engine call. No
// variable value needs to enter the task payload, confirmation response or audit.
func (q *request) checkRebuildPins(project string, raw any) error {
	if raw == nil {
		return nil
	}
	list, ok := raw.([]any)
	if !ok || len(list) > 32 {
		return reject(409, "构建参数清单无效，请重新预览")
	}
	seen := map[string]bool{}
	for _, entry := range list {
		pin := obj(entry)
		name := field(pin, "name")
		revision, ok := pin["revision"].(float64)
		if !ok || name == "" || seen[name] {
			return reject(409, "构建参数引用无效，请重新预览")
		}
		seen[name] = true
		var current int64
		var value string
		err := q.row(`select s.revision, v.value_text from project_environment_sets s
			join project_environment_set_variables v on v.environment_set_id=s.id
			where s.project_id=? and s.id=? and s.archived_at is null and v.key=?
			and v.is_secret=0 and v.credential_id is null and v.value_text is not null`,
			project, pin["environmentSetId"], pin["key"]).Scan(&current, &value)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (float64(current) != revision || strings.ContainsRune(value, 0))) {
			return reject(409, "构建参数 "+name+" 的来源已变化，请重新预览")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (q *request) queueImageRebuild(project, run, key string, p object, targets []sshTarget) (string, error) {
	recipe := obj(p["recipe"])
	service := field(p, "serviceId")
	env := deliveryIdentity("execution-graph", "delivery-scope", project)
	t := now()
	if _, err := q.exec(`insert into environments(id,project_id,name,slug,environment_type,created_at,updated_at)
		values(?,?,'执行图','_veyops_graph','CUSTOM',?,?) on conflict(id) do nothing`, env, project, t, t); err != nil {
		return "", err
	}
	if service == deliveryIdentity("execution-graph", "unscoped-artifacts", project) {
		if _, err := q.exec(`insert into services(id,project_id,name,slug,service_type,archived_at,created_at,updated_at)
			values(?,?,'项目级产物','_veyops_artifacts','CUSTOM',?,?,?) on conflict(id) do nothing`, service, project, t, t, t); err != nil {
			return "", err
		}
	} else {
		var active bool
		if err := q.row("select exists(select 1 from services where project_id=? and id=? and archived_at is null)", project, service).Scan(&active); err != nil {
			return "", err
		}
		if !active {
			return "", reject(409, "镜像产物所属服务已变化，请重新预览")
		}
	}
	location := "MANAGER"
	if len(targets) > 0 {
		location = "TARGET"
	}
	repoID, commit := "00000000-0000-4000-8000-000000000000", strings.Repeat("0", 40)
	if sources := items(recipe["sources"]); len(sources) > 0 {
		repoID = field(obj(sources[0]), "repositoryId")
		commit = field(obj(sources[0]), "commitSha")
	}
	if field(p, "reference") != "veyops-build/"+project+":"+commit+"-"+run || field(p, "reference") == field(p, "oldReference") {
		return "", reject(409, "重建预览缺少独立的镜像标签")
	}
	// Field order is part of the delivery profile's content-derived identity.
	def := struct {
		RepositoryID       string `json:"repositoryId"`
		BuildLocation      string `json:"buildLocation"`
		ArtifactType       string `json:"artifactType"`
		BuildImage         string `json:"buildImage"`
		RepoPath           string `json:"repoPath"`
		InstallCommand     string `json:"installCommand"`
		BuildCommand       string `json:"buildCommand"`
		OutputPath         string `json:"outputPath"`
		DeployPath         string `json:"deployPath"`
		StartCommand       string `json:"startCommand"`
		HealthCheckCommand string `json:"healthCheckCommand"`
		DockerfilePath     string `json:"dockerfilePath"`
		ComposeFilePath    string `json:"composeFilePath"`
		RegistryID         string `json:"registryId,omitempty"`
		Steps              []any  `json:"steps"`
	}{
		RepositoryID: repoID, BuildLocation: location, ArtifactType: "DOCKER_IMAGE",
		BuildImage: "node:22-bookworm", RepoPath: field(recipe, "contextPath"), OutputPath: "dist",
		DockerfilePath: field(recipe, "dockerfile"), ComposeFilePath: "compose.yaml",
		RegistryID: field(recipe, "registryId"), Steps: []any{},
	}
	profile := deliveryIdentity("execution-graph", project, service, "image-rebuild", 1, def, []string{})
	version := deliveryIdentity(profile, "definition")
	if _, err := q.exec(`insert into pipelines(id,project_id,service_id,name,enabled,current_version,created_at,updated_at)
		values(?,?,?,'历史镜像重建',1,1,?,?) on conflict(id) do nothing`, profile, project, service, t, t); err != nil {
		return "", err
	}
	if _, err := q.exec(`insert into pipeline_versions(id,pipeline_id,version,definition_json,created_by,created_at)
		values(?,?,1,?,?,?) on conflict(id) do nothing`, version, profile, encode(def), q.user.ID, t); err != nil {
		return "", err
	}
	snapshot := object{"projectId": project, "serviceId": service, "pipelineId": profile, "pipelineVersionId": version, "runId": run, "environmentId": env, "mode": "BUILD_ONLY", "commitSha": commit, "definition": def, "repository": object{"url": "", "credentialId": nil}, "artifactSources": recipe["sources"], "variables": object{}, "secretVariables": object{}}
	name := field(p, "name")
	if name == "" {
		name = field(p, "oldReference")
	}
	task, err := q.enqueueOperation(operationSubmission{kind: "IMAGE_REBUILD", name: "重建镜像 " + name, project: project, service: service, environment: env, confirmation: key, targets: targets, payload: object{"pipeline": snapshot, "imageRebuild": p, "steps": []any{}, "timeout": 1200, "strategy": "SEQUENTIAL", "maxParallel": 1, "failurePolicy": "STOP"}})
	if err != nil {
		return "", err
	}
	_, err = q.exec(`insert into pipeline_runs(id,task_id,pipeline_id,pipeline_version_id,project_id,service_id,environment_id,git_ref,commit_sha,build_location_snapshot,artifact_type_snapshot,created_at)
		values(?,?,?,?,?,?,?,?,?,?,'DOCKER_IMAGE',?)`, run, task, profile, version, project, service, env, commit, commit, location, t)
	return task, err
}
