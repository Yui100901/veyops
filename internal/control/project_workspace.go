package control

import (
	"strings"

	"github.com/Yui100901/veyops/internal/flowsteps"
	"github.com/Yui100901/veyops/internal/modules"
	"github.com/go-chi/chi/v5"
)

const emptyCanvas = `{"canvas":{"model":"FLOW_V2","nodes":[],"edges":[],"templates":[],"endpoints":[]},"flows":[]}`

type workspaceOptions struct {
	Flows    bool `json:"flows"`
	Delivery bool `json:"delivery"`
}

type workspaceState struct {
	workspaceOptions
	Revision  int64            `json:"revision"`
	Installed workspaceOptions `json:"installed"`
	Monitor   bool             `json:"monitor"`
}

func (q *request) installedWorkspace() workspaceOptions {
	return workspaceOptions{q.api.Plan.Has("flows"), q.api.Plan.Has("delivery")}
}

// Projects created before workspace profiles default to the installed set.
// The absence of a row is intentional for legacy imports and system scopes.
func (q *request) workspaceState(id string) (workspaceState, error) {
	installed := q.installedWorkspace()
	ws := workspaceState{workspaceOptions: installed, Installed: installed, Monitor: q.api.Plan.Has("monitor")}
	rows, e := q.rows("select flows_enabled,delivery_enabled,revision from project_workspaces where project_id=?", id)
	if e != nil {
		return ws, e
	}
	if len(rows) > 0 {
		ws.Flows = installed.Flows && rows[0]["flows_enabled"] == int64(1)
		ws.Delivery = installed.Delivery && rows[0]["delivery_enabled"] == int64(1)
		ws.Revision = rows[0]["revision"].(int64)
	}
	return ws, nil
}

func (q *request) decodeWorkspace(v any) (workspaceOptions, error) {
	var ws workspaceOptions
	raw := obj(v)
	_, flows := raw["flows"].(bool)
	_, delivery := raw["delivery"].(bool)
	if !flows || !delivery || nodeDecode(v, &ws) != nil {
		return ws, reject(400, "请明确选择是否启用执行链和交付配置")
	}
	available := q.installedWorkspace()
	if ws.Flows && !available.Flows || ws.Delivery && !available.Delivery {
		return ws, reject(409, "尚未安装对应的项目模块")
	}
	return ws, nil
}

func (q *request) storeWorkspace(project string, ws workspaceOptions, revision, stamp int64) error {
	_, e := q.exec(`insert into project_workspaces(project_id,flows_enabled,delivery_enabled,revision,updated_at) values(?,?,?,?,?)
 on conflict(project_id) do update set flows_enabled=case when ?=1 then excluded.flows_enabled else project_workspaces.flows_enabled end,delivery_enabled=case when ?=1 then excluded.delivery_enabled else project_workspaces.delivery_enabled end,revision=excluded.revision,updated_at=excluded.updated_at`,
		project, nodeBit(ws.Flows), nodeBit(ws.Delivery), revision, stamp, nodeBit(q.api.Plan.Has("flows")), nodeBit(q.api.Plan.Has("delivery")))
	return e
}

func (q *request) createWorkspace(id string, o object, t int64) error {
	ws := q.installedWorkspace()
	if v, ok := o["workspace"]; ok {
		var e error
		if ws, e = q.decodeWorkspace(v); e != nil {
			return e
		}
	}
	if !ws.Delivery {
		for _, k := range []string{"repositories", "services", "artifactDefinitions", "environmentSets"} {
			if len(items(o[k])) != 0 {
				return reject(400, "请先启用项目交付配置，再添加仓库、服务、变量集合或产物")
			}
		}
	}
	if e := q.storeWorkspace(id, ws, 1, t); e != nil {
		return e
	}
	canvas, explicit := o["initialCanvas"]
	if !ws.Flows {
		if explicit {
			return reject(400, "未启用执行链时无需指定画布")
		}
		return nil
	}
	draft := emptyCanvas
	if explicit && canvas != "EMPTY" {
		return reject(400, "新项目可选择空白画布，或省略此项以保留初始示例")
	}
	if !explicit && ws.Delivery {
		draft = initialGraph()
	}
	return q.ensureProjectGraph(id, draft, t)
}

func (q *request) ensureProjectGraph(id, draft string, stamp int64) error {
	_, e := q.exec(`insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,?,?,?) on conflict(project_id) do nothing`, id, id, draft, stamp, stamp)
	return e
}

func (a *API) workspaceRoutes(r chi.Router) {
	const base = "projects/{project}/workspace"
	a.direct(r, "GET", base, 200, signed, signedSnapshot((*request).workspaceOverview))
	a.route(r, "PUT", base, 200, operator, (*request).updateWorkspace)
	a.route(r, "GET", "projects/archived", 200, operator, (*request).archivedProjects)
	a.route(r, "POST", "projects/{project}/restore", 200, operator, (*request).restoreProject)
	a.workspaceLinkRoutes(r)
	a.sceneRoutes(r)
	a.operationRoutes(r)
	a.direct(r, "GET", base+"/monitors", 200, signed, signedSnapshot((*request).workspaceMonitors))
}
func (q *request) workspaceMonitors() (any, error) {
	project := q.graphProject()
	if e := q.project(project); e != nil {
		return nil, e
	}
	return q.rows(`select m.id,m.name,s.name as "serviceName" from service_monitors m left join services s on s.id=m.service_id where m.project_id=? and s.archived_at is null order by m.name,m.id`, project)
}
func (q *request) workspaceOverview() (any, error) {
	id := q.graphProject()
	if id == systemProject {
		return nil, grantDenied()
	}
	return q.projectInfo(id, true, true)
}
func (q *request) updateWorkspace() (any, error) {
	id := q.graphProject()
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	if e := q.project(id); e != nil {
		return nil, e
	}
	o, e := q.nodeBody("workspace", "expectedRevision")
	if e != nil {
		return nil, e
	}
	next, e := q.decodeWorkspace(o["workspace"])
	if e != nil {
		return nil, e
	}
	old, e := q.workspaceState(id)
	if e != nil {
		return nil, e
	}
	if next == old.workspaceOptions {
		return q.workspaceOverview()
	}
	if e = nodeRevision(o, old.Revision); e != nil {
		return nil, e
	}
	t := now()
	if old.Flows && !next.Flows || old.Delivery && !next.Delivery {
		var active int
		if e = q.row("select count(*) from execution_flow_runs where project_id=? and status in ("+activeRuns+")", id).Scan(&active); e != nil {
			return nil, e
		}
		if active > 0 {
			return nil, reject(409, "仍有执行链运行中，请先等待完成或取消")
		}
		if e = q.pauseWorkspace(id, t, !next.Flows); e != nil {
			return nil, e
		}
	}
	if next.Flows {
		if e = q.ensureProjectGraph(id, emptyCanvas, t); e != nil {
			return nil, e
		}
	}
	if e = q.storeWorkspace(id, next, old.Revision+1, t); e != nil {
		return nil, e
	}
	if e = q.audit("project.workspace", "project", id, object{"previous": old.workspaceOptions, "next": next, "revision": old.Revision + 1}); e != nil {
		return nil, e
	}
	return q.workspaceOverview()
}

func (q *request) pauseWorkspace(project string, at int64, all bool) error {
	if _, e := q.exec("update execution_graph_triggers set enabled=0,next_at=null,updated_at=? where project_id=? and enabled=1", at, project); e != nil {
		return e
	}
	if all {
		_, e := q.exec("update resource_event_consumers set enabled=0,revision=revision+1,created_at=? where project_id=? and destination='FLOW' and enabled=1", at, project)
		return e
	}
	return nil
}

func (q *request) archivedProjects() (any, error) {
	return q.rows(`select id,name,slug,deleted_at as "archivedAt" from projects where deleted_at is not null and id<>? order by deleted_at desc,id`, systemProject)
}
func (q *request) restoreProject() (any, error) {
	project := q.graphProject()
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	if project == systemProject {
		return nil, grantDenied()
	}
	o, e := q.nodeBody("archivedAt")
	if e != nil {
		return nil, e
	}
	stamp, ok := epochMillis(o["archivedAt"])
	if !ok || stamp <= 0 {
		return nil, reject(400, "请核对归档时间")
	}
	res, e := q.exec("update projects set deleted_at=null,updated_at=? where id=? and deleted_at=?", now(), project, stamp)
	if e != nil {
		return nil, e
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, reject(409, "项目归档状态已变化")
	}
	if e = q.audit("project.restore", "project", project, object{"archivedAt": stamp}); e != nil {
		return nil, e
	}
	return q.workspaceOverview()
}

// Registered route ownership also applies when only the project, rather
// than the installation, has disabled a feature.
func (q *request) workspaceRoute(method, path string) error {
	param := "project"
	if strings.HasPrefix(path, "projects/{id}/") {
		param = "id"
	} else if !strings.HasPrefix(path, "projects/{project}/") {
		return nil
	}
	owner := modules.RouteOwner(method, prefix+path)
	if owner != "flows" && owner != "delivery" {
		return nil
	}
	ws, e := q.workspaceState(chi.URLParam(q.Request, param))
	if e != nil {
		return e
	}
	if owner == "flows" && !ws.Flows || owner == "delivery" && !ws.Delivery {
		return reject(409, "此项目未启用对应功能，请在项目概览中开启")
	}
	return nil
}

func (q *request) workspaceEntry(project string, flow object) error {
	ws, e := q.workspaceState(project)
	if e != nil {
		return e
	}
	if !ws.Flows {
		return reject(409, "此项目未启用执行链")
	}
	if !ws.Delivery {
		r := flowsteps.Needs(flow)
		if r.Repository || r.Workspace || r.Artifact || r.Release {
			return reject(409, "此项目未启用交付配置")
		}
	}
	return nil
}
