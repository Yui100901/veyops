package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/go-chi/chi/v5"
)

func (q *request) targetReferences(kind, id string, remove bool) ([]object, error) {
	mode := "all"
	where := " where deleted_at is null"
	if remove {
		mode = "remove"
		where = ""
	}
	projects, e := q.rows("select id,name,slug,deleted_at from projects" + where + " order by name,id")
	if e != nil {
		return nil, e
	}
	out := []object{}
	for _, p := range projects {
		pid := field(p, "id")
		refs, e := q.projectRefs(referenceScope{pid, mode, p["deleted_at"] != nil, 20})
		if e != nil {
			return nil, e
		}
		selected := []object{}
		for _, r := range refs {
			if r["resourceType"] == kind && r["resourceId"] == id {
				if remove {
					out = append(out, withSource(r, "projectId", pid))
					if len(out) >= 20 {
						return out, nil
					}
				} else {
					selected = append(selected, r)
				}
			}
		}
		if !remove && len(selected) > 0 {
			out = append(out, object{"id": pid, "name": p["name"], "slug": p["slug"], "references": selected})
		}
	}
	return out, nil
}

func (q *request) resourceExists(kind, id string, removing bool) error {
	table, filter := "servers", ""
	switch kind {
	case "SERVER_GROUP":
		table = "server_groups"
	case "CREDENTIAL":
		table, filter = "credentials", " and type<>'ENVIRONMENT_VARIABLE'"
	case "SERVER":
		if removing {
			filter = " and (is_active=1 or exists(select 1 from nodes n where n.server_id=servers.id and n.state='PAUSED'))"
		}
	default:
		return fmt.Errorf("invalid resource type")
	}
	var ok bool
	if e := q.row("select exists(select 1 from "+table+" where id=?"+filter+")", id).Scan(&ok); e != nil {
		return e
	}
	if !ok {
		return reject(404, "资源不存在")
	}
	return nil
}
func (q *request) removeReferenced(kind, id string) (any, error) {
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	if e := q.resourceExists(kind, id, true); e != nil {
		return nil, e
	}
	refs, e := q.targetReferences(kind, id, true)
	if e != nil {
		return nil, e
	}
	if len(refs) > 0 {
		return nil, &problem{status: 409, message: "资源仍被运行、任务或配置引用，请先替换或停用", references: refs}
	}
	var action, resource string
	switch kind {
	case "SERVER":
		action, resource = "server.delete", "server"
		if err := q.checkServerRemoval(id); err != nil {
			return nil, err
		}
		if err := q.detachNodeGroups(id); err != nil {
			return nil, err
		}
		_, e = q.exec("update servers set is_active=0,updated_at=? where id=?", now(), id)
		if e == nil {
			_, e = q.exec("update nodes set state='REMOVED' where id=? and state='PAUSED'", id)
		}
	case "SERVER_GROUP":
		action, resource = "server-group.delete", "server-group"
		_, e = q.exec("delete from server_groups where id=?", id)
	case "CREDENTIAL":
		rows, err := q.rows("select definition_json from pipeline_versions where definition_json like ?", "%"+id+"%")
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			var p object
			if err = json.Unmarshal([]byte(field(row, "definition_json")), &p); err != nil {
				return nil, err
			}
			for _, n := range items(p["nodes"]) {
				for _, v := range items(at(n, "variables")) {
					if at(v, "credentialId") == id {
						return nil, reject(409, "凭据被流水线环境节点引用")
					}
				}
			}
		}
		action, resource = "credential.delete", "credential"
		_, e = q.exec("delete from credentials where id=? and type<>'ENVIRONMENT_VARIABLE'", id)
		if e != nil && foreignKeyConflict(e) {
			return nil, reject(409, "凭据仍被资源或历史任务引用，可以停用")
		}
	}
	if e != nil {
		return nil, e
	}
	return success(), q.audit(action, resource, id, nil)
}
func (a *API) targetResourceRoutes(r chi.Router) {
	for path, kind := range map[string]string{"servers": "SERVER", "server-groups": "SERVER_GROUP"} {
		a.route(r, "GET", path+"/{id}", 200, signed, func(q *request) (any, error) { return q.targetDetail(kind, chi.URLParam(q.Request, "id")) })
		a.route(r, "GET", path+"/{id}/project-references", 200, signed, func(q *request) (any, error) {
			id := chi.URLParam(q.Request, "id")
			if kind == "SERVER_GROUP" {
				if _, err := q.nodeGroup(id, true); err != nil {
					return nil, err
				}
			}
			if e := q.resourceExists(kind, id, false); e != nil {
				return nil, e
			}
			return q.targetReferences(kind, id, false)
		})
		if kind == "SERVER" {
			a.route(r, "DELETE", path+"/{id}", 200, admin, guardNodeChange("node", false, func(q *request) (any, error) { return q.removeReferenced(kind, chi.URLParam(q.Request, "id")) }))
		}
	}
}

func foreignKeyConflict(err error) bool {
	var pg interface{ SQLState() string }
	var lite interface{ Code() int }
	return errors.As(err, &pg) && pg.SQLState() == "23503" || errors.As(err, &lite) && (lite.Code() == 787 || lite.Code() == 1811 && strings.Contains(err.Error(), "FOREIGN KEY"))
}

func (q *request) detachNodeGroups(id string) error {
	if _, err := q.exec("update server_groups set revision=revision+1,member_revision=member_revision+1 where id in (select group_id from node_group_members where node_id=?)", id); err != nil {
		return err
	}
	_, err := q.exec("delete from node_group_members where node_id=?", id)
	return err
}
