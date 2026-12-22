package control

import (
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"slices"
	"strings"
)

const scenePath = "projects/{project}/workspace/scenes"

type sceneRole struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Kind       string            `json:"kind"`
	Capability nodeCapabilityRef `json:"capability,omitempty"`
	Inputs     map[string]string `json:"inputs,omitempty"`
	Outputs    map[string]string `json:"outputs,omitempty"`
	Min        int               `json:"min"`
	Max        int               `json:"max"`
	Operations []string          `json:"operations"`
}
type sceneBinding struct {
	Node        string   `json:"nodeId,omitempty"`
	Group       string   `json:"groupId,omitempty"`
	Environment string   `json:"environmentId,omitempty"`
	Server      string   `json:"serverId,omitempty"`
	Grants      []string `json:"grantIds,omitempty"`
}
type sceneInstance struct {
	ID       string                  `json:"id"`
	Name     string                  `json:"name"`
	Users    []string                `json:"userIds"`
	Bindings map[string]sceneBinding `json:"bindings"`
}
type sceneSpec struct {
	Roles     []sceneRole     `json:"roles"`
	Instances []sceneInstance `json:"instances"`
}
type sceneRecord struct {
	sceneInstance
	Revision int64
	Digest   string
}
type sceneSet struct {
	Revision  int64
	Roles     []sceneRole
	Instances map[string]sceneRecord
}

func (a *API) sceneRoutes(r chi.Router) {
	a.direct(r, "GET", scenePath, 200, admin, readSnapshot(admin, (*request).getScenes))
	a.direct(r, "GET", scenePath+"/available", 200, operator, readSnapshot(operator, (*request).getScenes))
	a.direct(r, "POST", scenePath+"/preview", 200, admin, readSnapshot(admin, (*request).saveScenes))
	a.route(r, "PUT", scenePath, 200, admin, (*request).saveScenes)
}

func (q *request) sceneSet(project, instance string) (sceneSet, error) {
	out := sceneSet{Instances: map[string]sceneRecord{}, Roles: []sceneRole{}}
	rows, e := q.rows("select revision,roles_json from project_scene_sets where project_id=?", project)
	if e != nil || len(rows) == 0 {
		return out, e
	}
	out.Revision = rows[0]["revision"].(int64)
	if e = json.Unmarshal([]byte(field(rows[0], "roles_json")), &out.Roles); e != nil {
		return out, e
	}
	stmt := "select instance_id,spec_json,revision,mapping_key from project_scene_instances where project_id=?"
	args := []any{project}
	if instance != "" {
		stmt += " and instance_id=?"
		args = append(args, instance)
	}
	rows, e = q.rows(stmt, args...)
	if e != nil {
		return out, e
	}
	for _, r := range rows {
		var instance sceneInstance
		if e = json.Unmarshal([]byte(field(r, "spec_json")), &instance); e != nil {
			return out, e
		}
		out.Instances[instance.ID] = sceneRecord{instance, r["revision"].(int64), field(r, "mapping_key")}
	}
	return out, nil
}

func (s sceneSet) role(id string) (sceneRole, bool) {
	for _, role := range s.Roles {
		if role.ID == id {
			return role, true
		}
	}
	return sceneRole{}, false
}

func (q *request) getScenes() (any, error) {
	project := q.graphProject()
	if e := q.project(project); e != nil {
		return nil, e
	}
	s, e := q.sceneSet(project, "")
	if e != nil {
		return nil, e
	}
	choices := strings.HasSuffix(q.URL.Path, "/available")
	instances := []sceneInstance{}
	revisions := map[string]int64{}
	for _, v := range s.Instances {
		inst := v.sceneInstance
		if choices {
			if !slices.Contains(inst.Users, q.user.ID) {
				continue
			}
			inst.Bindings = nil
			inst.Users = nil
		}
		instances = append(instances, inst)
		revisions[inst.ID] = v.Revision
	}
	slices.SortFunc(instances, func(a, b sceneInstance) int { return strings.Compare(a.ID, b.ID) })
	return object{"revision": s.Revision, "roles": s.Roles, "instances": instances, "revisions": revisions}, nil
}

func (q *request) saveScenes() (any, error) {
	preview := strings.HasSuffix(q.URL.Path, "/preview")
	project := q.graphProject()
	if !preview {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
	}
	if e := q.project(project); e != nil {
		return nil, e
	}
	body, e := q.nodeBody("expectedRevision", "expectedImpact", "spec")
	if e != nil {
		return nil, e
	}
	var spec sceneSpec
	if nodeDecode(body["spec"], &spec) != nil || spec.Roles == nil || spec.Instances == nil || len(spec.Roles) > 24 || len(spec.Instances) > 500 || len(spec.Instances) > 0 && len(spec.Roles) == 0 {
		return nil, reject(400, "请提交完整的角色与实例列表，最多 24 种角色、500 个实例")
	}
	old, e := q.sceneSet(project, "")
	if e != nil {
		return nil, e
	}
	if e = nodeRevision(body, old.Revision); e != nil {
		return nil, e
	}
	plan, e := q.prepareScenes(project, old, spec)
	if e != nil {
		return nil, e
	}
	impact, e := q.sceneImpact(project, plan)
	if e != nil {
		return nil, e
	}
	stamp := selectionHash([]any{project, q.user.ID, old.Revision, spec, plan.Digests, impact})
	impact["impact"] = stamp
	if preview {
		return impact, nil
	}
	if body["expectedImpact"] != stamp {
		return nil, reject(409, "场景、授权或受影响的入口已变化，请重新预览")
	}
	if !plan.Changed {
		return q.getScenes()
	}
	revision, at := old.Revision+1, now()
	if _, e = q.exec(`insert into project_scene_sets(project_id,roles_json,revision,updated_at) values(?,?,?,?)
 on conflict(project_id) do update set roles_json=excluded.roles_json,revision=excluded.revision,updated_at=excluded.updated_at`, project, encode(spec.Roles), revision, at); e != nil {
		return nil, e
	}
	// Remove only affected rows. The FK drops the source index before replacements
	// so that moving or exchanging sensors in one atomic edit is possible.
	for _, id := range plan.Affected {
		if _, e = q.exec("delete from project_scene_instances where project_id=? and instance_id=?", project, id); e != nil {
			return nil, e
		}
	}
	for _, id := range plan.Affected {
		inst, ok := plan.Instances[id]
		if !ok {
			continue
		}
		if _, e = q.exec(`insert into project_scene_instances(project_id,instance_id,spec_json,revision,mapping_key,updated_at) values(?,?,?,?,?,?)`, project, id, encode(inst), revision, plan.Digests[id], at); e != nil {
			return nil, e
		}
		for _, source := range plan.Sources[id] {
			if _, e = q.exec("insert into project_scene_sources(project_id,role_id,node_id,instance_id) values(?,?,?,?)", project, source.Role, source.Node, id); e != nil {
				return nil, e
			}
		}
	}
	if e = q.audit("project.scenes.update", "project", project, object{"revision": revision, "instances": plan.Affected, "impact": stamp}); e != nil {
		return nil, e
	}
	return q.getScenes()
}
