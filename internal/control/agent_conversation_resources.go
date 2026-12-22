package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

func (q *request) checkConversationResource(ref object) error {
	return q.checkConversationAction(ref, "get_task")
}

func (q *request) checkConversationAction(ref object, taskAction string) error {
	kind, id, requested := field(ref, "kind"), field(ref, "id"), field(ref, "projectId")
	if !q.api.Plan.Resource(kind) {
		return reject(409, "所选资源的模块未启用，请移除后重试")
	}
	var project string
	var hosts, repos []string
	var err error
	action := "get_project"
	switch kind {
	case "SERVER":
		action = "list_servers"
		var exists bool
		err = q.row("select exists(select 1 from servers where id=? and is_active=1)", id).Scan(&exists)
		if err == nil && !exists {
			err = sql.ErrNoRows
		}
		hosts = []string{id}
	case "PROJECT":
		project = id
	case "OPERATION_PLAN":
		action = "get_operation_plan"
		var def string
		err = q.row("select v.definition_json from operation_plans p join operation_plan_versions v on v.plan_id=p.id and v.version=p.current_version where p.id=? and p.enabled=1", id).Scan(&def)
		if err == nil {
			d, e := parseObject(def)
			if e != nil {
				return e
			}
			project = field(d, "projectId")
		}
	case "TASK":
		action = taskAction
		var owner, raw string
		var service string
		err = q.row("select coalesce(project_id,''),coalesce(service_id,''),created_by,payload_json from tasks where id=? and deleted_at is null", id).Scan(&project, &service, &owner, &raw)
		if err != nil {
			break
		}
		if project == "" && owner != q.user.ID && q.user.Role != "ADMIN" {
			return reject(403, "无权读取该运维任务的 AI 上下文")
		}
		if service != "" {
			var parent string
			if err = q.row("select project_id from services where id=?", service).Scan(&parent); err != nil {
				break
			}
			if project != "" && project != parent {
				return reject(403, "任务服务与项目不一致")
			}
			project = parent
		}
		payload, e := parseObject(raw)
		if e != nil {
			return e
		}
		repos = taskConversationRepos(payload)
		// Go graph tasks only store the command link. Resolve the immutable
		// run to apply its repository restrictions to attachments and tools.
		if payload["graphCommand"] != nil {
			var bound failurePayload
			if json.Unmarshal([]byte(raw), &bound) != nil {
				return reject(403, "无法核验执行图任务来源")
			}
			valid, e := q.bindAgentGraph(id, project, &bound)
			if e != nil {
				return e
			}
			if !valid {
				return reject(403, "无法核验执行图任务来源")
			}
			hosts = append(hosts, bound.Targets[0].ID)
			repos = append(repos, bound.repos...)
		}
		targets, e := q.rows("select coalesce(server_id,'deleted') as id from task_targets where task_id=?", id)
		if e != nil {
			return e
		}
		for _, t := range targets {
			hosts = append(hosts, field(t, "id"))
		}
	case "REPOSITORY", "SERVICE", "ARTIFACT_DEFINITION", "ENVIRONMENT_SET":
		if requested == "" {
			return reject(400, "请指定资源所属的项目")
		}
		table := map[string]string{"REPOSITORY": "repositories", "SERVICE": "services", "ARTIFACT_DEFINITION": "project_artifact_definitions", "ENVIRONMENT_SET": "project_environment_sets"}[kind]
		query := "select project_id from " + table + " where id=? and project_id=?"
		if kind != "ARTIFACT_DEFINITION" {
			query += " and archived_at is null"
		}
		err = q.row(query, id, requested).Scan(&project)
		if kind == "REPOSITORY" {
			repos = []string{id}
		}
		if kind == "ARTIFACT_DEFINITION" || kind == "ENVIRONMENT_SET" {
			action = "list_project_resources"
		}
	default:
		return reject(400, "资源类型无效")
	}
	if errors.Is(err, sql.ErrNoRows) || err == nil && requested != "" && requested != project {
		return reject(404, "所选资源不存在或不属于该项目")
	}
	if err != nil {
		return err
	}
	if project != "" {
		if err = q.project(project); err != nil {
			return err
		}
	}
	return q.conversationReadAccess(action, project, hosts, repos)
}

func (q *request) conversationReadAccess(action, project string, hosts, repos []string) error {
	rows, err := q.rows("select scope_json from ai_permission_policies where scope_key='system' or project_id=?", project)
	if err != nil {
		return err
	}
	for _, row := range rows {
		var s conversationScope
		if err = json.Unmarshal([]byte(field(row, "scope_json")), &s); err != nil {
			return err
		}
		if err := s.checkRead(action, project, hosts, repos); err != nil {
			return err
		}
	}
	return nil
}

func (s conversationScope) checkRead(action, project string, hosts, repos []string) error {
	if !permitsID(s.ProjectIDs, project) || slices.Contains(s.DeniedActions, action) {
		return reject(403, "资源不在当前 AI 授权范围内")
	}
	for _, host := range hosts {
		if !permitsID(s.ServerIDs, host) {
			return reject(403, "服务器不在当前 AI 授权范围内")
		}
	}
	for _, repo := range repos {
		if !permitsID(s.RepositoryIDs, repo) {
			return reject(403, "仓库不在当前 AI 授权范围内")
		}
	}
	return nil
}

// Read all policies once per tool snapshot instead of re-querying them for
// each server, repository or project in the response.
func checkToolScope(scopes map[string]proposalScope, action, project string, hosts, repos []string) error {
	if err := scopes[""].checkRead(action, project, hosts, repos); err != nil {
		return err
	}
	if project != "" {
		return scopes[project].checkRead(action, project, hosts, repos)
	}
	return nil
}

func (q *request) checkChatResource(c ownedConversation, ref object) error {
	if err := q.checkConversationResource(ref); err != nil {
		return err
	}
	if ref["kind"] == "SERVER" {
		if c.page["kind"] == "COMMAND_TARGETS" && !slices.Contains(items(c.page["serverIds"]), ref["id"]) {
			return reject(403, "服务器不在当前运维选择范围内")
		}
		if c.project != "" {
			return q.conversationReadAccess("list_servers", c.project, []string{field(ref, "id")}, nil)
		}
	}
	return nil
}

// Only structured source identities participate in grants. Task commands,
// variable values and user-facing descriptions are opaque.
func taskConversationRepos(payload object) []string {
	pipeline, module, plan := obj(payload["pipeline"]), obj(payload["graphModule"]), obj(at(payload, "simplifiedAction", "plan"))
	graph := obj(pipeline["graph"])
	def := obj(pipeline["definition"])
	repos := []string{}
	add := func(item any) {
		id := field(obj(item), "repositoryId")
		if id != "" && id != "00000000-0000-4000-8000-000000000000" {
			repos = append(repos, id)
		}
	}
	for _, item := range []any{def, graph["workspace"], at(graph, "variables", "workspace"), at(graph, "variables", "environmentFile"), pipeline["graphReleaseEnvironmentFile"],
		at(pipeline, "graphDeployment", "template"), module["source"], module["workspace"], at(module, "variables", "workspace"), at(module, "variables", "environmentFile"),
		module["environmentFile"], plan["dotenv"]} {
		add(item)
	}
	for _, n := range items(def["nodes"]) {
		if at(n, "type") == "CHECKOUT" {
			add(n)
		}
	}
	for _, v := range obj(graph["dependencies"]) {
		add(v)
	}
	for _, entries := range []any{pipeline["artifactSources"], pipeline["graphReleaseEnvironmentFiles"], at(plan, "workspaceSource", "sources"), plan["environmentFiles"]} {
		for _, item := range items(entries) {
			add(item)
		}
	}
	for _, v := range items(plan["sources"]) {
		add(at(v, "source"))
	}
	return repos
}
