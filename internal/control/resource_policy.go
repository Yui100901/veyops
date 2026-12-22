package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// No user row means the existing, global role. A restricted account with no
// grants has no resources. Never treat a broken record as an unrestricted one.
type resourceScope struct {
	Restricted            bool     `json:"restricted"`
	ProjectIDs            []string `json:"projectIds"`
	ServerIDs             []string `json:"serverIds"`
	CommandServerIDs      []string `json:"commandServerIds"`
	EnvironmentIDs        []string `json:"environmentIds"`
	HistoryEnvironmentIDs []string `json:"historyEnvironmentIds"`
	RunEnvironmentIDs     []string `json:"runEnvironmentIds"`
	Revision              string   `json:"revision"`
}

func emptyResourceScope() resourceScope {
	return resourceScope{
		ProjectIDs: []string{}, ServerIDs: []string{}, CommandServerIDs: []string{},
		EnvironmentIDs: []string{}, RunEnvironmentIDs: []string{}, HistoryEnvironmentIDs: []string{},
	}
}

// A deployment environment binds published entry points to hosts. It does
// not grant access to the project's variable sets or their secrets.
type releaseEnvironment struct {
	Protected bool     `json:"protected,omitempty"` // workspace projection only
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	ProjectID string   `json:"projectId"`
	FlowIDs   []string `json:"flowIds"`
	ServerIDs []string `json:"serverIds"`
	Revision  string   `json:"revision"`
}

const (
	resourceUserPrefix        = "access:user:"
	resourceEnvironmentPrefix = "access:environment:"
)

func (q *request) resourceScopeFor(userID string) (resourceScope, error) {
	scope := emptyResourceScope()
	var raw string
	err := q.row("select value_json from system_settings where key=?", resourceUserPrefix+userID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return scope, nil
	}
	if err != nil {
		return resourceScope{}, err
	}
	if json.Unmarshal([]byte(raw), &scope) != nil || !scope.Restricted || scope.Revision == "" {
		return resourceScope{}, reject(403, "账号的资源范围不可用，请联系管理员")
	}
	scope.normalize()
	return scope, nil
}

func (s *resourceScope) normalize() {
	for _, ids := range []*[]string{&s.ProjectIDs, &s.ServerIDs, &s.CommandServerIDs, &s.EnvironmentIDs, &s.RunEnvironmentIDs, &s.HistoryEnvironmentIDs} {
		if *ids == nil {
			*ids = []string{}
		}
	}
}

func (q *request) releaseEnvironments() ([]releaseEnvironment, error) {
	rows, err := q.rows("select key,value_json from system_settings where key like ? order by key", resourceEnvironmentPrefix+"%")
	if err != nil {
		return nil, err
	}
	environments := make([]releaseEnvironment, 0, len(rows))
	for _, row := range rows {
		var env releaseEnvironment
		if json.Unmarshal([]byte(field(row, "value_json")), &env) != nil || resourceEnvironmentPrefix+env.ID != row["key"] ||
			env.ID == "" || env.ProjectID == "" || env.Revision == "" || len(env.ServerIDs) == 0 || len(env.FlowIDs) == 0 {
			return nil, reject(409, "发布环境设置无效，请联系管理员")
		}
		environments = append(environments, env)
	}
	return environments, nil
}

func (a *API) resourcePolicyRoutes(r chi.Router) {
	a.grantRoutes(r)
	a.resourceHistoryRoutes(r)
	a.route(r, "GET", "users/{id}/access", 200, admin, readSnapshot(admin, func(q *request) (any, error) {
		id := chi.URLParam(q.Request, "id")
		user, err := q.userByID(id)
		if err != nil {
			return nil, err
		}
		scope, err := q.resourceScopeFor(id)
		if err != nil || !scope.Restricted {
			return scope, err
		}
		c, err := q.resourceCatalog(scope)
		if err != nil {
			return nil, err
		}
		return c.effectiveScope(scope, field(user, "role")), nil
	}))
	a.route(r, "PUT", "users/{id}/access", 200, admin, (*request).saveResourceScope)
	a.route(r, "GET", "access/catalog", 200, admin, readSnapshot(admin, func(q *request) (any, error) {
		return q.resourceCatalog(emptyResourceScope())
	}))
	a.route(r, "GET", "access/workspace", 200, signed, signedSnapshot((*request).accessWorkspace))
	a.route(r, "PUT", "access/environments", 200, admin, (*request).saveReleaseEnvironment)
	a.route(r, "DELETE", "access/environments/{id}", 200, admin, (*request).deleteReleaseEnvironment)
}

type resourceFlow struct {
	EnvironmentRole string                    `json:"-"`
	Scenes          []object                  `json:"scenes,omitempty"`
	RequiresScene   bool                      `json:"requiresScene,omitempty"`
	DeployOnly      bool                      `json:"deployOnly,omitempty"`
	ArtifactInputs  []deliverySelector        `json:"artifactInputs,omitempty"`
	Parameters      []graphdraft.RunParameter `json:"parameters,omitempty"`
	ID              string                    `json:"id"`
	Name            string                    `json:"name"`
	Version         int64                     `json:"version"`
}

type resourceProject struct {
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Flows []resourceFlow `json:"flows"`
}

type resourceCatalog struct {
	Projects     []resourceProject    `json:"projects"`
	Servers      []object             `json:"servers"`
	Environments []releaseEnvironment `json:"environments"`
}

func resourceIntersection(ids, allowed []string) []string {
	filtered := []string{}
	for _, id := range ids {
		if slices.Contains(allowed, id) {
			filtered = append(filtered, id)
		}
	}
	return filtered
}

func (c resourceCatalog) activeServers() []string {
	ids := make([]string, 0, len(c.Servers))
	for _, server := range c.Servers {
		ids = append(ids, field(server, "id"))
	}
	return ids
}

func (c resourceCatalog) publishedFlows(projectID string) []string {
	for _, p := range c.Projects {
		if p.ID == projectID {
			ids := make([]string, 0, len(p.Flows))
			for _, flow := range p.Flows {
				ids = append(ids, flow.ID)
			}
			return ids
		}
	}
	return nil
}

// Return purpose-built summaries. General project and server APIs also carry
// credential identifiers, scripts and other settings outside these grants.
func (q *request) resourceCatalog(scope resourceScope) (resourceCatalog, error) {
	c := resourceCatalog{Projects: []resourceProject{}, Servers: []object{}, Environments: []releaseEnvironment{}}
	servers, err := q.rows("select id,name from servers where is_active=1 order by name,id")
	if err != nil {
		return c, err
	}
	for _, server := range servers {
		if !scope.Restricted || slices.Contains(scope.ServerIDs, field(server, "id")) {
			c.Servers = append(c.Servers, server)
		}
	}
	environments, err := q.releaseEnvironments()
	if err != nil {
		return c, err
	}
	active := c.activeServers()
	allowedFlows := map[string][]string{}
	for _, env := range environments {
		if scope.Restricted {
			if !slices.Contains(scope.EnvironmentIDs, env.ID) || !slices.Contains(scope.ProjectIDs, env.ProjectID) {
				continue
			}
			env.ServerIDs = resourceIntersection(env.ServerIDs, active)
			if len(env.ServerIDs) == 0 {
				continue
			}
			allowedFlows[env.ProjectID] = append(allowedFlows[env.ProjectID], env.FlowIDs...)
		}
		c.Environments = append(c.Environments, env)
	}
	query := `select p.id,p.name,v.version,v.definition_json from projects p
		left join execution_graphs g on g.project_id=p.id
		left join execution_graph_versions v on v.graph_id=g.id and v.version=g.published_version
			and v.retired_at is null and v.operation_plan_version_id is null
		where p.id<>? and p.deleted_at is null`
	args := []any{systemProject}
	if scope.Restricted {
		if len(scope.ProjectIDs) == 0 {
			return c, nil
		}
		query += " and p.id in (" + strings.Repeat("?,", len(scope.ProjectIDs)-1) + "?)"
		for _, id := range scope.ProjectIDs {
			args = append(args, id)
		}
	}
	projects, err := q.rows(query+" order by p.name,p.id", args...)
	if err != nil {
		return c, err
	}
	for _, row := range projects {
		p := resourceProject{ID: field(row, "id"), Name: field(row, "name"), Flows: []resourceFlow{}}
		if version, ok := row["version"].(int64); ok && (!scope.Restricted || len(allowedFlows[p.ID]) > 0) {
			var def struct {
				Canvas struct{ Model string }
				Flows  []struct {
					ID, Name, Model string
					Nodes, Edges    []any
				}
			}
			if err := json.Unmarshal([]byte(field(row, "definition_json")), &def); err != nil {
				return c, err
			}
			for _, f := range def.Flows {
				if def.Canvas.Model == "FLOW_V2" && f.Model == "FLOW_V2" && (!scope.Restricted || slices.Contains(allowedFlows[p.ID], f.ID)) {
					start := obj(findObject(f.Nodes, "type", "START")["start"])
					args, _ := graphdraft.ReadRunParameters(start)
					inputs := memberInputs(object{"nodes": f.Nodes, "edges": f.Edges}, start)
					only := len(inputs) > 0 && len(items(start["sources"])) == 0 && findObject(f.Nodes, "type", "BUILD") == nil && findObject(f.Nodes, "type", "CHECKOUT") == nil
					for _, input := range inputs {
						if input.Parameter == "workspaceArtifactId" {
							only = false
						}
					}
					p.Flows = append(p.Flows, resourceFlow{ID: f.ID, Name: f.Name, Version: version, EnvironmentRole: field(start, "environmentRoleId"), RequiresScene: len(sceneRolesIn(object{"nodes": f.Nodes})) > 0, Parameters: args, ArtifactInputs: inputs, DeployOnly: only})
				}
			}
		}
		c.Projects = append(c.Projects, p)
	}
	if scope.Restricted {
		valid := []releaseEnvironment{}
		for _, env := range c.Environments {
			env.FlowIDs = resourceIntersection(env.FlowIDs, c.publishedFlows(env.ProjectID))
			if len(env.FlowIDs) > 0 {
				valid = append(valid, env)
			}
		}
		c.Environments = valid
	}
	return c, nil
}

// A deleted environment or an archived server must not remain an invisible
// grant in the editor: dropping stale IDs lets an administrator save again.
func (c resourceCatalog) effectiveScope(scope resourceScope, role string) resourceScope {
	projects, envs := []string{}, []string{}
	for _, p := range c.Projects {
		projects = append(projects, p.ID)
	}
	for _, env := range c.Environments {
		envs = append(envs, env.ID)
	}
	scope.ProjectIDs = resourceIntersection(scope.ProjectIDs, projects)
	scope.ServerIDs = resourceIntersection(scope.ServerIDs, c.activeServers())
	scope.EnvironmentIDs = resourceIntersection(scope.EnvironmentIDs, envs)
	scope.HistoryEnvironmentIDs = resourceIntersection(scope.HistoryEnvironmentIDs, scope.EnvironmentIDs)
	scope.RunEnvironmentIDs = resourceIntersection(scope.RunEnvironmentIDs, scope.EnvironmentIDs)
	scope.CommandServerIDs = resourceIntersection(scope.CommandServerIDs, scope.ServerIDs)
	if role == "VIEWER" {
		scope.CommandServerIDs = []string{}
		scope.RunEnvironmentIDs = []string{}
	}
	return scope
}

func (q *request) accessWorkspace() (any, error) {
	scope, err := q.resourceScopeFor(q.user.ID)
	if err != nil {
		return nil, err
	}
	c, err := q.resourceCatalog(scope)
	if err != nil {
		return nil, err
	}
	scope = c.effectiveScope(scope, q.user.Role)
	if err = q.scopedSceneChoices(c, scope); err != nil {
		return nil, err
	}
	boundaries, err := q.productionBoundaries()
	if err != nil {
		return nil, err
	}
	for i, env := range c.Environments {
		for _, b := range boundaries {
			if b.env.ID == env.ID {
				c.Environments[i].Protected = true
				break
			}
		}
	}
	protected := protectedServerIDs(boundaries)
	scope.CommandServerIDs = slices.DeleteFunc(scope.CommandServerIDs, func(id string) bool { return protected[id] })
	// Filter both by creator and the *current* environment. A target, entry
	// point or environment removed since submission must disappear from history.
	envExpr := "json_extract(inputs_json,'$.resourceEnvironmentId')"
	if q.api.Database.Dialect == "postgres" {
		envExpr = "inputs_json::jsonb->>'resourceEnvironmentId'"
	}
	rows, err := q.rows(`select id,project_id as "projectId",flow_id as "flowId",execution_server_id as "serverId",
		status,version,created_at as "createdAt",`+envExpr+` as "environmentId"
		from execution_flow_runs where created_by=? and deleted_at is null order by created_at desc,id desc limit 30`, q.user.ID)
	if err != nil {
		return nil, err
	}
	runs := []object{}
	for _, run := range rows {
		for _, env := range c.Environments {
			if env.ID == run["environmentId"] && env.ProjectID == run["projectId"] && slices.Contains(env.FlowIDs, field(run, "flowId")) && slices.Contains(env.ServerIDs, field(run, "serverId")) {
				runs = append(runs, run)
				break
			}
		}
	}
	return object{"projects": c.Projects, "servers": c.Servers, "environments": c.Environments, "scope": scope, "runs": runs}, nil
}

func validResourceIDs(ids []string, max int, valid func(string) bool) bool {
	if len(ids) > max {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !valid(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func (q *request) storeResourceRecord(key string, value any) error {
	_, err := q.exec(`insert into system_settings(key,value_json,updated_at) values(?,?,?)
		on conflict(key) do update set value_json=excluded.value_json,updated_at=excluded.updated_at`, key, encode(value), now())
	return err
}

func (q *request) saveResourceScope() (any, error) {
	id := chi.URLParam(q.Request, "id")
	if id == q.user.ID {
		return nil, reject(409, "不能修改自己的资源权限")
	}
	o, err := q.body("restricted", "revision", "projectIds", "serverIds", "commandServerIds", "environmentIds", "runEnvironmentIds", "historyEnvironmentIds")
	if err != nil {
		return nil, err
	}
	next := emptyResourceScope()
	if json.Unmarshal(q.raw, &next) != nil || o["restricted"] == nil || o["revision"] == nil {
		return nil, reject(400, "请提供访问范围和当前权限版本")
	}
	next.normalize()
	for _, ids := range [][]string{next.ProjectIDs, next.ServerIDs, next.CommandServerIDs, next.EnvironmentIDs, next.RunEnvironmentIDs, next.HistoryEnvironmentIDs} {
		if !validResourceIDs(ids, 500, buildFilterID) || !next.Restricted && len(ids) > 0 {
			return nil, reject(400, "资源标识重复、无效、过多或与全局访问冲突")
		}
	}
	// The route holds the user management lock. Lock the subject before
	// taking the graph lock, in the same order used by execution requests.
	var role string
	query := "select role from users where id=?"
	if q.api.Database.Dialect == "postgres" {
		query += " for update"
	}
	err = q.row(query, id).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "用户不存在")
	}
	if err != nil {
		return nil, err
	}
	if role == "ADMIN" {
		return nil, reject(409, "管理员使用全局访问")
	}
	if role != "OPERATOR" && len(next.RunEnvironmentIDs)+len(next.CommandServerIDs) > 0 {
		return nil, reject(400, "查看者不能获取运行或命令权限")
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	prev, err := q.resourceScopeFor(id)
	if err != nil {
		return nil, err
	}
	if prev.Revision != next.Revision {
		return nil, reject(409, "权限已变化，请刷新后再保存")
	}
	if next.Restricted {
		c, err := q.resourceCatalog(next)
		if err != nil {
			return nil, err
		}
		if len(c.Projects) != len(next.ProjectIDs) || len(c.Servers) != len(next.ServerIDs) || len(c.Environments) != len(next.EnvironmentIDs) ||
			len(resourceIntersection(next.CommandServerIDs, next.ServerIDs)) != len(next.CommandServerIDs) ||
			len(resourceIntersection(next.HistoryEnvironmentIDs, next.EnvironmentIDs)) != len(next.HistoryEnvironmentIDs) ||
			len(resourceIntersection(next.RunEnvironmentIDs, next.EnvironmentIDs)) != len(next.RunEnvironmentIDs) {
			return nil, reject(400, "资源不可用或超出所选范围，环境需包含所属项目和至少一台已授权服务器")
		}
		next.Revision = uuid.NewString()
		if err = q.storeResourceRecord(resourceUserPrefix+id, next); err != nil {
			return nil, err
		}
	} else {
		next.Revision = ""
		if _, err = q.exec("delete from system_settings where key=?", resourceUserPrefix+id); err != nil {
			return nil, err
		}
	}
	// Unrestricted users have no scope record. Keep an account revision
	// across a global -> restricted -> global round trip so earlier release
	// approvals cannot become valid again after the record is removed.
	t := now()
	if _, err = q.exec("update users set updated_at=case when updated_at>=? then updated_at+1 else ? end where id=?", t, t, id); err != nil {
		return nil, err
	}
	if err = q.revoke(id); err != nil {
		return nil, err
	}
	return next, q.audit("user.access.update", "user", id, object{"before": prev, "after": next})
}

// Expanding a shared environment would extend the operation rights of
// every member who already has the intersecting host. Require an explicit
// grant for the new boundaries instead of silently widening those rights.
func (q *request) checkEnvironmentExpansion(prev, next releaseEnvironment) error {
	if prev.ID == "" || len(resourceIntersection(next.ServerIDs, prev.ServerIDs)) == len(next.ServerIDs) &&
		len(resourceIntersection(next.FlowIDs, prev.FlowIDs)) == len(next.FlowIDs) {
		return nil
	}
	rows, err := q.rows("select value_json from system_settings where key like ?", resourceUserPrefix+"%")
	if err != nil {
		return err
	}
	for _, row := range rows {
		var s resourceScope
		if json.Unmarshal([]byte(field(row, "value_json")), &s) != nil || !s.Restricted {
			return reject(409, "资源授权记录异常")
		}
		if slices.Contains(s.EnvironmentIDs, prev.ID) {
			return reject(409, "此环境已授权给成员。请先移除授权再扩展范围，或新建环境单独授权")
		}
	}
	return nil
}

func (q *request) saveReleaseEnvironment() (any, error) {
	if _, err := q.body("id", "name", "projectId", "flowIds", "serverIds", "revision"); err != nil {
		return nil, err
	}
	var env releaseEnvironment
	if json.Unmarshal(q.raw, &env) != nil {
		return nil, reject(400, "无效的发布环境")
	}
	env.Name = strings.TrimSpace(env.Name)
	if !validText(env.Name, 1, 80) || strings.ContainsAny(env.Name, "\x00\r\n") || !buildFilterID(env.ProjectID) ||
		len(env.FlowIDs) == 0 || !validResourceIDs(env.FlowIDs, 200, flowPath.MatchString) ||
		len(env.ServerIDs) == 0 || !validResourceIDs(env.ServerIDs, 200, buildFilterID) {
		return nil, reject(400, "请输入环境名称，选择有效项目、已发布入口和可用服务器")
	}
	if err := q.graphLock(); err != nil {
		return nil, err
	}
	c, err := q.resourceCatalog(emptyResourceScope())
	if err != nil {
		return nil, err
	}
	if len(resourceIntersection(env.FlowIDs, c.publishedFlows(env.ProjectID))) != len(env.FlowIDs) ||
		len(resourceIntersection(env.ServerIDs, c.activeServers())) != len(env.ServerIDs) {
		return nil, reject(400, "所选入口未发布或服务器已不可用")
	}
	var prev releaseEnvironment
	for _, other := range c.Environments {
		if other.ID == env.ID {
			prev = other
		} else if other.ProjectID == env.ProjectID && strings.EqualFold(other.Name, env.Name) {
			return nil, reject(409, "同一项目的环境名称不能重复")
		}
	}
	if env.ID != "" && prev.ID == "" {
		return nil, reject(404, "发布环境不存在")
	}
	if prev.Revision != env.Revision || prev.ID != "" && prev.ProjectID != env.ProjectID {
		return nil, reject(409, "发布环境版本冲突或所属项目变更，请刷新后重试")
	}
	if prev.ID != "" {
		if err = q.requireUnprotectedEnvironment(prev.ID); err != nil {
			return nil, err
		}
	}
	if err = q.checkEnvironmentExpansion(prev, env); err != nil {
		return nil, err
	}
	action := "access.environment.update"
	if env.ID == "" {
		env.ID = uuid.NewString()
		action = "access.environment.create"
	}
	env.Revision = uuid.NewString()
	if err = q.storeResourceRecord(resourceEnvironmentPrefix+env.ID, env); err != nil {
		return nil, err
	}
	return env, q.audit(action, "release-environment", env.ID, object{"projectId": env.ProjectID, "flowIds": env.FlowIDs, "serverIds": env.ServerIDs, "revision": env.Revision})
}

func (q *request) deleteReleaseEnvironment() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	envs, err := q.releaseEnvironments()
	if err != nil {
		return nil, err
	}
	for _, env := range envs {
		if env.ID != id {
			continue
		}
		if err = q.requireUnprotectedEnvironment(id); err != nil {
			return nil, err
		}
		if env.Revision != q.URL.Query().Get("revision") {
			return nil, reject(409, "发布环境已变化，请刷新后重试")
		}
		if _, err = q.exec("delete from system_settings where key=?", resourceEnvironmentPrefix+id); err != nil {
			return nil, err
		}
		if _, err = q.exec("delete from system_settings where key=?", "access:artifact-sources:"+id); err != nil {
			return nil, err
		}
		return success(), q.audit("access.environment.delete", "release-environment", id, object{"projectId": env.ProjectID, "revision": env.Revision})
	}
	return nil, reject(404, "发布环境不存在")
}
