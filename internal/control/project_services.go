package control

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

var resourceSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func (a *API) serviceWrites(r chi.Router) {
	const base = "projects/{project}/services"
	a.direct(r, "POST", base+"/generate-addresses", 200, operator, generateLinks)
	for _, path := range []string{base, base + "/{service}"} {
		a.route(r, "GET", path, 200, signed, func(q *request) (any, error) {
			project, id := chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "service")
			if e := q.project(project); e != nil {
				return nil, e
			}
			rows, e := q.projectServices(project, id)
			if e != nil {
				return nil, e
			}
			if id != "" {
				if len(rows) == 0 {
					return nil, reject(404, "服务不存在")
				}
				return rows[0], nil
			}
			return rows, nil
		})
	}
	save := func(q *request) (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		project := chi.URLParam(q.Request, "project")
		if e := q.project(project); e != nil {
			return nil, e
		}
		o, e := q.body("name", "slug", "serviceType", "description", "logCollection", "addresses", "artifactDefinitionIds", "expectedRevision")
		if e != nil {
			return nil, e
		}
		return q.saveProjectService(project, chi.URLParam(q.Request, "service"), o)
	}
	a.route(r, "POST", base, 201, operator, save)
	a.route(r, "PATCH", base+"/{service}", 200, operator, save)
}
func (q *request) saveProjectService(project, id string, o object) (object, error) {
	create := id == ""
	prev := object{"service_type": "WEB", "description": "", "log_settings_json": `{"enabled":false,"mode":"DOCKER","serverIds":[]}`}
	revision := int64(1)
	if !create {
		rs, e := q.rows("select * from services where project_id=? and id=? and archived_at is null", project, id)
		if e != nil {
			return nil, e
		}
		if len(rs) == 0 {
			return nil, reject(404, "服务不存在")
		}
		prev = rs[0]
		current := prev["revision"].(int64)
		expected, ok := o["expectedRevision"].(float64)
		if !ok || expected < 1 {
			return nil, reject(400, "请输入有效的服务修订号")
		}
		if expected != float64(current) {
			return nil, &problem{status: 409, message: "服务已被其他用户修改，请重新载入当前版本", details: object{"currentRevision": current}}
		}
		revision = current + 1
	} else if _, has := o["expectedRevision"]; has {
		return nil, reject(400, "新服务不能携带修订号")
	}
	name, slug, kind, desc := field(prev, "name"), field(prev, "slug"), field(prev, "service_type"), field(prev, "description")
	for k, dest := range map[string]*string{"name": &name, "slug": &slug, "serviceType": &kind, "description": &desc} {
		if raw, ok := o[k]; ok {
			v, ok := raw.(string)
			if !ok {
				return nil, reject(400, "服务参数无效")
			}
			*dest = v
		}
	}
	name = strings.TrimSpace(name)
	if !validText(name, 1, 100) || !resourceSlug.MatchString(slug) || !validText(desc, 0, 2000) || !slices.Contains([]string{"WEB", "API", "WORKER", "SCHEDULED_JOB", "STATIC_SITE", "DOCKER_SERVICE", "CUSTOM"}, kind) {
		return nil, reject(400, "请输入有效的服务名称、标识和类型")
	}
	runtime := prev["runtime_name"]
	var dup bool
	if e := q.row("select exists(select 1 from services where project_id=? and slug=? and id<>?)", project, slug, id).Scan(&dup); e != nil {
		return nil, e
	}
	if dup {
		return nil, reject(409, "该项目中服务标识已存在")
	}
	if create {
		id = uuid.NewString()
		var projectSlug string
		if e := q.row("select slug from projects where id=?", project).Scan(&projectSlug); e != nil {
			return nil, e
		}
		rt := projectSlug + "." + slug
		var used bool
		if e := q.row("select exists(select 1 from services where runtime_name=?)", rt).Scan(&used); e != nil {
			return nil, e
		}
		if used {
			rt += "." + id
		}
		runtime = rt
		if _, e := q.exec("insert into services(id,project_id,name,slug,service_type,description,runtime_name,created_at,updated_at) values(?,?,?,?,?,?,?,?,?)", id, project, name, slug, kind, desc, rt, now(), now()); e != nil {
			return nil, e
		}
	} else {
		if _, e := q.exec("update services set name=?,slug=?,service_type=?,description=?,revision=?,updated_at=? where id=? and project_id=?", name, slug, kind, desc, revision, now(), id, project); e != nil {
			return nil, e
		}
	}
	raw, changed := o["addresses"]
	links, removed, e := q.serviceLinks(id, raw, changed)
	if e != nil {
		return nil, e
	}
	var logs collection
	if value, has := o["logCollection"]; has {
		rt, _ := runtime.(string)
		logs, e = q.syncLocations(project, id, name, rt, value)
		if e != nil {
			return nil, e
		}
		if _, e = q.exec("update services set log_settings_json=? where id=?", encode(logs), id); e != nil {
			return nil, e
		}
	} else {
		if e = json.Unmarshal([]byte(field(prev, "log_settings_json")), &logs); e != nil {
			return nil, e
		}
		logs.expand()
	}
	if !create && name != prev["name"] {
		if _, e = q.exec("update service_monitors set name=?,revision=revision+1 where service_id=? and name=?", name, id, prev["name"]); e != nil {
			return nil, e
		}
	}
	details := object{"serviceId": id, "revision": revision, "removedAddressIds": removed}
	if raw, has := o["artifactDefinitionIds"]; has {
		ids, e := q.replaceServiceDefinitions(project, id, raw)
		if e != nil {
			return nil, e
		}
		details["artifactDefinitionIds"] = ids
	}
	if v, ok := o["logCollection"]; ok {
		details["logCollection"] = v
	}
	action := "service.update"
	if create {
		action = "service.create"
	}
	return object{"id": id, "projectId": project, "name": name, "slug": slug, "serviceType": kind, "runtimeName": runtime, "description": desc, "revision": revision, "logCollection": logs, "addresses": links}, q.audit(action, "project", project, details)
}

func (q *request) replaceServiceDefinitions(project, id string, raw any) ([]string, error) {
	var e error
	var ids []string
	if json.Unmarshal([]byte(encode(raw)), &ids) != nil || ids == nil || len(ids) > 100 || len(ids) != len(distinct(ids)) {
		return nil, reject(400, "请选择当前项目的产物定义")
	}
	var n int
	if e = q.row("select count(*) from project_artifact_definitions where project_id=? and id in("+q.listParam()+")", project, encode(ids)).Scan(&n); e != nil {
		return nil, e
	}
	if n != len(ids) {
		return nil, reject(400, "请选择当前项目的产物定义")
	}
	if _, e = q.exec("delete from project_artifact_definition_services where service_id=?", id); e != nil {
		return nil, e
	}
	for _, aid := range ids {
		if _, e = q.exec("insert into project_artifact_definition_services(artifact_definition_id,service_id) values(?,?)", aid, id); e != nil {
			return nil, e
		}
	}
	return ids, nil
}
