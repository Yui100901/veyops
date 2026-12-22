package control

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/flowsteps"
	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const operationPath = "projects/{project}/workspace/operations"

type operationCaller struct {
	Project string `json:"projectId"`
	Flow    string `json:"flowId"`
}

type operationSpec struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Flow        string            `json:"flowId"`
	Version     int64             `json:"version"`
	Sources     []string          `json:"allowedSources"`
	Users       []string          `json:"userIds"`
	Callers     []operationCaller `json:"callers"`
	Timeout     int64             `json:"timeoutSeconds"`
	Concurrent  int               `json:"maxConcurrent"`
	Environment string            `json:"environmentId,omitempty"`
	Server      string            `json:"serverId,omitempty"`
}

type projectOperation struct {
	operationSpec
	ID         string                    `json:"id"`
	Project    string                    `json:"projectId"`
	Revision   int64                     `json:"revision"`
	Enabled    bool                      `json:"enabled"`
	Parameters []graphdraft.RunParameter `json:"parameters"`
	Outputs    map[string]string         `json:"outputs"`
	Scene      bool                      `json:"requiresScene"`
}

func (a *API) operationRoutes(r chi.Router) {
	a.direct(r, "GET", operationPath, 200, operator, readSnapshot(operator, (*request).getProjectOperations))
	a.direct(r, "POST", operationPath+"/check", 200, admin, readSnapshot(admin, (*request).saveProjectOperation))
	a.route(r, "PUT", operationPath, 200, admin, (*request).saveProjectOperation)
	a.route(r, "POST", operationPath+"/{operation}/disable", 200, admin, (*request).disableProjectOperation)
	a.direct(r, "POST", operationPath+"/{operation}/preview", 200, operator, (*request).invokeProjectOperation)
	a.direct(r, "POST", operationPath+"/{operation}/run", 201, operator, (*request).invokeProjectOperation)
}

func (q *request) operationByID(id string) (projectOperation, error) {
	var op projectOperation
	rows, e := q.rows("select contract_json from project_operations where id=?", id)
	if e != nil {
		return op, e
	}
	if len(rows) != 1 || json.Unmarshal([]byte(field(rows[0], "contract_json")), &op) != nil || op.ID != id {
		return op, reject(404, "项目操作不存在或已失效")
	}
	return op, nil
}

func (op projectOperation) allows(project, flow string) bool {
	return slices.ContainsFunc(op.Callers, func(c operationCaller) bool { return c.Project == project && (flow == "" || c.Flow == flow) })
}

func (op projectOperation) source(source string) graphStart {
	in := graphStart{project: op.Project, flowID: op.Flow, version: op.Version, inputs: object{}}
	if source == "FLOW_CALL" {
		in.triggerType, in.triggerRule, in.ruleVersion = source, op.ID, op.Revision
	}
	return in
}

// An ACL names actors, never a service identity. Both projects are checked
// again for the same principal when a step becomes runnable.
func (q *request) operationAccess(op projectOperation, rev int64, source string, caller operationCaller) (string, error) {
	if !op.Enabled || op.Revision != rev {
		return "", reject(409, "项目操作已停用或修订已变化，请重新选择")
	}
	if !slices.Contains(op.Users, q.user.ID) || !slices.Contains(op.Sources, source) {
		return "", reject(403, "当前成员或调用来源未获项目操作授权")
	}
	if source == "FLOW_CALL" {
		if caller.Flow == "" || !op.allows(caller.Project, caller.Flow) {
			return "", reject(403, "调用项目与入口未经单独授权")
		}
		if _, _, e := q.grantActor(caller.Project, q.user.ID); e != nil {
			return "", e
		}
		ws, e := q.workspaceState(caller.Project)
		if e != nil {
			return "", e
		}
		if !ws.Flows {
			return "", reject(403, "调用项目已关闭执行链")
		}
	}
	user, stamp, e := q.grantActor(op.Project, q.user.ID)
	if e != nil {
		return "", e
	}
	if user.Restricted || user.Role != "ADMIN" && user.Role != "OPERATOR" {
		return "", grantDenied()
	}
	if op.Environment != "" {
		env, _, err := q.checkRunAccess(q.user.ID, op.Environment, op.Flow, op.Server)
		if err != nil || env.ProjectID != op.Project {
			return "", reject(403, "项目操作的环境或目标已失效")
		}
	}
	return stamp, nil
}

func operationSignature(op *projectOperation, flow object) error {
	nodes := items(flow["nodes"])
	params, e := graphdraft.ReadRunParameters(obj(findObject(nodes, "type", "START")["start"]))
	if e != nil {
		return reject(400, e.Error())
	}
	for _, p := range params {
		if !flowsteps.PublicKey(p.Key) || flowsteps.Sensitive(p.Default) {
			return reject(400, "项目操作仅开放非敏感参数")
		}
	}
	op.Parameters = params
	op.Outputs = map[string]string{}
	for _, raw := range items(findObject(nodes, "type", "END")["reads"]) {
		key := field(obj(raw), "as")
		if !flowsteps.PublicKey(key) || slices.Contains([]string{"status", "operationId", "operationName", "revision", "projectId", "childRunId", "approvalId", "deadlineAt", "parameters", "sceneId", "callId"}, key) {
			return reject(400, "操作结果须使用非敏感且未保留的字段名")
		}
		op.Outputs[key] = field(obj(raw), "type")
	}
	op.Scene = len(sceneRolesIn(flow)) > 0
	return nil
}

func (q *request) validateOperation(op *projectOperation) error {
	if op.Callers == nil {
		op.Callers = []operationCaller{}
	}
	if strings.ContainsRune(op.Name+op.Description, 0) || !validText(op.Name, 1, 80) || strings.TrimSpace(op.Name) == "" || !validText(op.Description, 0, 500) || flowsteps.Sensitive(op.Name) || flowsteps.Sensitive(op.Description) ||
		!flowPath.MatchString(op.Flow) || op.Version < 1 || op.Timeout < 1 || op.Timeout > 604800 || op.Concurrent < 1 || op.Concurrent > 32 ||
		len(op.Users) < 1 || !validResourceIDs(op.Users, 100, func(s string) bool { return validText(s, 1, 100) }) || len(op.Sources) < 1 || !validResourceIDs(op.Sources, 2, func(s string) bool { return s == "MANUAL" || s == "FLOW_CALL" }) {
		return reject(400, "请检查名称、入口版本、成员、来源、超时（1–604800 秒）和并发（1–32）")
	}
	if len(op.Callers) > 32 || slices.Contains(op.Sources, "FLOW_CALL") != (len(op.Callers) > 0) {
		return reject(400, "图内调用必须逐一登记调用入口，最多 32 个")
	}
	for i, c := range op.Callers {
		if c.Project == "" {
			c.Project = op.Project
			op.Callers[i] = c
		}
		if !flowPath.MatchString(c.Flow) || !buildFilterID(c.Project) || slices.Contains(op.Callers[:i], c) || c.Project == op.Project && c.Flow == op.Flow {
			return reject(400, "调用范围重复、无效或包含自身")
		}
		if e := q.project(c.Project); e != nil {
			return e
		}
	}
	for _, u := range op.Users {
		user, _, e := q.grantActor(op.Project, u)
		if e != nil || user.Restricted || user.Role != "ADMIN" && user.Role != "OPERATOR" {
			return reject(400, "请选择可执行项目操作的有效成员")
		}
	}
	var pub *controlRunPlan
	for _, source := range op.Sources {
		p, e := q.currentRunPublication(op.source(source), false)
		if e != nil {
			return e
		}
		pub = p
	}
	if e := q.workspaceEntry(op.Project, pub.flow); e != nil {
		return e
	}
	if flowsteps.Needs(pub.flow).Server {
		if !q.api.Plan.Has("delivery") || !buildFilterID(op.Environment) || !buildFilterID(op.Server) {
			return reject(400, "服务器操作须固定一个已授权环境和一台服务器")
		}
		env, _, e := q.checkRunAccess(q.user.ID, op.Environment, op.Flow, op.Server)
		if fixed := frozenServerIDs(pub.flow, nil); e != nil || env.ProjectID != op.Project || len(fixed) > 0 && (len(fixed) != 1 || fixed[0] != op.Server) {
			return reject(403, "环境、入口或服务器不匹配")
		}
	} else if op.Environment != "" || op.Server != "" {
		return reject(400, "平台入口无需发布环境或执行服务器")
	}
	if e := operationSignature(op, pub.flow); e != nil {
		return e
	}
	return q.checkOperationTree(graphStart{project: op.Project, flowID: op.Flow}, pub.flow)
}

func (q *request) saveProjectOperation() (any, error) {
	preview := strings.HasSuffix(q.URL.Path, "/check")
	if !preview {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
	}
	project := q.graphProject()
	if e := q.project(project); e != nil {
		return nil, e
	}
	b, e := q.nodeBody("id", "spec", "expectedRevision", "expectedContract")
	if e != nil {
		return nil, e
	}
	id := field(b, "id")
	if len(id) != 39 || !strings.HasPrefix(id, "op-") || uuid.Validate(strings.TrimPrefix(id, "op-")) != nil {
		return nil, reject(400, "请使用有效的项目操作标识")
	}
	op := projectOperation{Project: project, ID: id, Enabled: true, Revision: 1}
	if nodeDecode(b["spec"], &op.operationSpec) != nil {
		return nil, reject(400, "项目操作参数格式无效")
	}
	op.Name = strings.TrimSpace(op.Name)
	rows, e := q.rows("select id,project_id,revision from project_operations where id=? or (project_id=? and name=?)", id, project, op.Name)
	if e != nil {
		return nil, e
	}
	for _, r := range rows {
		if r["project_id"] != project || r["id"] != id {
			return nil, reject(409, "项目操作名称或标识已使用")
		}
		op.Revision = r["revision"].(int64) + 1
	}
	if e = nodeRevision(b, op.Revision-1); e != nil {
		return nil, e
	}
	if e = q.validateOperation(&op); e != nil {
		return nil, e
	}
	digest := selectionHash([]any{q.user.ID, op})
	if preview {
		return object{"operation": op, "contract": digest}, nil
	}
	if b["expectedContract"] != digest {
		return nil, reject(409, "操作定义或入口已变化，请重新核对")
	}
	_, e = q.exec(`insert into project_operations(id,project_id,name,revision,enabled,contract_json,updated_by,updated_at) values(?,?,?,?,1,?,?,?)
 on conflict(id) do update set name=excluded.name,revision=excluded.revision,enabled=1,contract_json=excluded.contract_json,updated_by=excluded.updated_by,updated_at=excluded.updated_at`,
		id, project, op.Name, op.Revision, encode(op), q.user.ID, now())
	if e != nil {
		return nil, e
	}
	return op, q.audit("project.operation.save", "project-operation", id, object{"projectId": project, "revision": op.Revision, "version": op.Version, "callers": op.Callers, "userIds": op.Users})
}

func (q *request) disableProjectOperation() (any, error) {
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	b, e := q.nodeBody("expectedRevision")
	if e != nil {
		return nil, e
	}
	op, e := q.operationByID(chi.URLParam(q.Request, "operation"))
	if e != nil {
		return nil, e
	}
	if op.Project != q.graphProject() {
		return nil, grantDenied()
	}
	if e = nodeRevision(b, op.Revision); e != nil {
		return nil, e
	}
	op.Revision++
	op.Enabled = false
	_, e = q.exec("update project_operations set enabled=0,revision=?,contract_json=?,updated_by=?,updated_at=? where id=?", op.Revision, encode(op), q.user.ID, now(), op.ID)
	if e != nil {
		return nil, e
	}
	return op, q.audit("project.operation.disable", "project-operation", op.ID, object{"projectId": op.Project, "revision": op.Revision})
}

func (q *request) operationCatalog(project string, editor bool) ([]object, error) {
	out := []object{}
	stmt := "select contract_json from project_operations where project_id=? order by name,id"
	args := []any{project}
	if editor {
		stmt = "select contract_json from project_operations where enabled=1 order by name,id"
		args = nil
	}
	rows, e := q.rows(stmt, args...)
	if e != nil {
		return nil, e
	}
	for _, row := range rows {
		var op projectOperation
		if e = json.Unmarshal([]byte(field(row, "contract_json")), &op); e != nil {
			return nil, e
		}
		manager := !editor && q.user.Role == "ADMIN"
		if !manager && (!op.Enabled || !slices.Contains(op.Users, q.user.ID)) {
			continue
		}
		if editor && !op.allows(project, "") {
			continue
		}
		v := object{"id": op.ID, "projectId": op.Project, "name": op.Name, "description": op.Description, "flowId": op.Flow, "version": op.Version, "revision": op.Revision, "enabled": op.Enabled, "parameters": op.Parameters, "outputs": op.Outputs, "requiresScene": op.Scene, "timeoutSeconds": op.Timeout, "maxConcurrent": op.Concurrent, "allowedSources": op.Sources, "canRun": false}
		if manager {
			v["spec"] = op.operationSpec
		}
		if op.Enabled {
			for _, source := range op.Sources {
				if editor && source != "FLOW_CALL" {
					continue
				}
				pub, err := q.currentRunPublication(op.source(source), false)
				if err == nil {
					err = q.workspaceEntry(op.Project, pub.flow)
				}
				if err != nil {
					var issue *problem
					if !errors.As(err, &issue) {
						return nil, err
					}
					v["diagnostic"] = issue.message
				} else if source == "MANUAL" {
					_, err = q.operationAccess(op, op.Revision, source, operationCaller{})
					v["canRun"] = err == nil
				}
			}
		}
		if editor {
			permitted := []string{}
			for _, c := range op.Callers {
				if c.Project == project {
					if _, e := q.operationAccess(op, op.Revision, "FLOW_CALL", c); e == nil {
						permitted = append(permitted, c.Flow)
					}
				}
			}
			if len(permitted) == 0 || v["diagnostic"] != nil {
				continue
			}
			v["callerFlowIds"] = permitted
		}
		if op.Scene && slices.Contains(op.Users, q.user.ID) {
			s, err := q.sceneSet(op.Project, "")
			if err != nil {
				return nil, err
			}
			scenes := []object{}
			for _, x := range s.Instances {
				if slices.Contains(x.Users, q.user.ID) {
					scenes = append(scenes, object{"id": x.ID, "name": x.Name})
				}
			}
			slices.SortFunc(scenes, func(a, b object) int { return strings.Compare(field(a, "id"), field(b, "id")) })
			v["scenes"] = scenes
		}
		out = append(out, v)
	}
	return out, nil
}
func (q *request) getProjectOperations() (any, error) {
	project := q.graphProject()
	if e := q.project(project); e != nil {
		return nil, e
	}
	return q.operationCatalog(project, false)
}
