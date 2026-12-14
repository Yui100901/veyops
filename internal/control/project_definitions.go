package control

import (
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"regexp"
	"strings"
)

var artifactEnvSeparators = regexp.MustCompile(`[^A-Z0-9]+`)

func artifactEnvKey(slug string) string {
	return artifactEnvSeparators.ReplaceAllString(strings.ToUpper(slug), "_")
}

func artifactVariable(slug string) string {
	return "VEYOPS_ARTIFACT_" + artifactEnvKey(slug)
}

func (q *request) definitionViews(project, id string) ([]object, error) {
	query := `select d.id,d.project_id as "projectId",d.name,d.slug,p.slug as parent,d.description,d.kind,d.relative_path as "relativePath",d.created_at as "createdAt",d.updated_at as "updatedAt",l.service_id from project_artifact_definitions d join projects p on p.id=d.project_id left join project_artifact_definition_services l on l.artifact_definition_id=d.id where d.project_id=?`
	args := []any{project}
	if id != "" {
		query += " and d.id=?"
		args = append(args, id)
	}
	rows, e := q.rows(query+" order by d.name,d.slug,l.service_id", args...)
	if e != nil {
		return nil, e
	}
	result := []object{}
	by := map[string]object{}
	for _, r := range rows {
		key := field(r, "id")
		svc := r["service_id"]
		d := by[key]
		if d == nil {
			d = r
			d["serviceIds"] = []string{}
			slug := field(d, "slug")
			d["environmentVariable"] = artifactVariable(slug)
			d["qualifiedIdentifier"] = field(d, "parent") + "/" + slug
			delete(d, "parent")
			delete(d, "service_id")
			by[key] = d
			result = append(result, d)
		}
		if s, ok := svc.(string); ok {
			d["serviceIds"] = append(d["serviceIds"].([]string), s)
		}
	}
	if id != "" && len(result) == 0 {
		return nil, reject(404, "项目产物定义不存在")
	}
	return result, nil
}
func (a *API) projectDefinitions(r chi.Router) {
	const base = "projects/{project}/artifact-definitions"
	get := func(q *request) (any, error) {
		project, id := chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "definition")
		if e := q.project(project); e != nil {
			return nil, e
		}
		rows, e := q.definitionViews(project, id)
		if e != nil {
			return nil, e
		}
		if id != "" {
			return rows[0], nil
		}
		return rows, nil
	}
	a.route(r, "GET", base, 200, signed, get)
	a.route(r, "GET", base+"/{definition}", 200, signed, get)
	a.route(r, "POST", base, 201, operator, saveDefinition)
	a.route(r, "PATCH", base+"/{definition}", 200, operator, saveDefinition)
	a.route(r, "PUT", "projects/{project}/services/{service}/artifact-definitions", 200, operator, func(q *request) (any, error) {
		project, service := chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "service")
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		if e := q.project(project); e != nil {
			return nil, e
		}
		var found bool
		if e := q.row("select exists(select 1 from services where id=? and project_id=? and archived_at is null)", service, project).Scan(&found); e != nil {
			return nil, e
		}
		if !found {
			return nil, reject(404, "项目服务已归档或不存在")
		}
		o, e := q.body("artifactDefinitionIds")
		if e != nil {
			return nil, e
		}
		ids, e := q.replaceServiceDefinitions(project, service, o["artifactDefinitionIds"])
		if e != nil {
			return nil, e
		}
		if _, e = q.exec("update services set revision=revision+1,updated_at=? where id=?", now(), service); e != nil {
			return nil, e
		}
		return object{"artifactDefinitionIds": ids}, q.audit("service.artifact_definitions.replace", "service", service, object{"projectId": project, "artifactDefinitionIds": ids})
	})
}
func saveDefinition(q *request) (any, error) {
	project, id := chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "definition")
	create := id == ""
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	if e := q.project(project); e != nil {
		return nil, e
	}
	keys := []string{"name", "description", "relativePath", "serviceIds"}
	if create {
		keys = append(keys, "slug", "kind")
		id = uuid.NewString()
	}
	o, e := q.body(keys...)
	if e != nil {
		return nil, e
	}
	ids := []string{}
	raw, linked := o["serviceIds"]
	if linked {
		if json.Unmarshal([]byte(encode(raw)), &ids) != nil || ids == nil || len(ids) > 100 || len(ids) != len(distinct(ids)) {
			return nil, reject(400, "关联服务无效")
		}
		var n int
		if e = q.row("select count(*) from services s where s.project_id=? and s.id in("+q.listParam()+") and (s.archived_at is null or exists(select 1 from project_artifact_definition_services l where l.service_id=s.id and l.artifact_definition_id=?))", project, encode(ids), id).Scan(&n); e != nil {
			return nil, e
		}
		if n != len(ids) {
			return nil, reject(400, "请选择当前项目中未归档的服务")
		}
	}
	if create {
		if e = q.insertDefinition(project, id, o, ids); e != nil {
			return nil, e
		}
	} else {
		rows, e := q.definitionViews(project, id)
		if e != nil {
			return nil, e
		}
		merged := rows[0]
		for _, key := range []string{"name", "description", "relativePath"} {
			if v, ok := o[key]; ok {
				if _, valid := v.(string); !valid {
					return nil, reject(400, "产物字段无效")
				}
				merged[key] = v
			}
		}
		spec, e := definitionFields(merged)
		if e != nil {
			return nil, e
		}
		if linked {
			if _, e = q.exec("delete from project_artifact_definition_services where artifact_definition_id=?", id); e != nil {
				return nil, e
			}
			for _, s := range ids {
				if _, e = q.exec("insert into project_artifact_definition_services(artifact_definition_id,service_id) values(?,?)", id, s); e != nil {
					return nil, e
				}
			}
		}
		if _, e = q.exec("update project_artifact_definitions set name=?,description=?,relative_path=?,updated_at=? where id=?", spec.name, spec.desc, spec.relative, now(), id); e != nil {
			return nil, e
		}
		details := object{"projectId": project}
		if _, ok := o["name"]; ok {
			details["name"] = spec.name
		}
		if _, ok := o["relativePath"]; ok {
			details["relativePath"] = spec.relative
		}
		if linked {
			details["serviceIds"] = ids
		}
		if e = q.audit("artifact_definition.update", "artifact_definition", id, details); e != nil {
			return nil, e
		}
	}
	rows, e := q.definitionViews(project, id)
	if e != nil {
		return nil, e
	}
	return rows[0], nil
}
