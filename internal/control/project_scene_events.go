package control

import (
	"encoding/json"
	"slices"
)

type sceneEventPlan struct {
	Scene scenePin `json:"scene"`
	Plan  string   `json:"plan"`
}

// The source identity comes from an admitted event. A payload can supply
// values but can never choose a scene or change the grant used to enter it.
func (q *request) eventScene(project string, s flowEventSpec, source string) (scenePin, error) {
	rows, e := q.rows(`select i.spec_json,i.revision,i.mapping_key,p.roles_json from project_scene_sources t
 join project_scene_instances i on i.project_id=t.project_id and i.instance_id=t.instance_id
 join project_scene_sets p on p.project_id=i.project_id
 where t.project_id=? and t.role_id=? and t.node_id=?`, project, s.Role, source)
	if e != nil {
		return scenePin{}, e
	}
	if len(rows) != 1 {
		return scenePin{}, reject(409, "事件来源没有唯一的场景实例，请检查来源角色与授权")
	}
	r := rows[0]
	var inst sceneInstance
	var set sceneSet
	if e = json.Unmarshal([]byte(field(r, "spec_json")), &inst); e != nil {
		return scenePin{}, e
	}
	if e = json.Unmarshal([]byte(field(r, "roles_json")), &set.Roles); e != nil {
		return scenePin{}, e
	}
	role, ok := set.role(s.Role)
	if !ok || !slices.Contains(role.Operations, "SUBSCRIBE") || s.Field != "" && role.Outputs[s.Field] == "" || !slices.Contains(inst.Users, q.user.ID) || !slices.Contains(inst.Bindings[s.Role].Grants, s.Grant) {
		return scenePin{}, grantDenied()
	}
	return scenePin{inst.ID, r["revision"].(int64), field(r, "mapping_key")}, nil
}

// Seal one plan per source when the rule is confirmed. During a sweep check
// only the matching plan, so changing room 101 cannot pause room 102.
func (q *request) previewEventScenes(project, id string, revision int64, b *flowEventBinding) (*controlRunPlan, error) {
	if b.Spec.Role == "" {
		_, p, pin, e := q.planEventRule(project, id, revision, *b, "", false)
		b.Plan = pin
		return p, e
	}
	b.ScenePlans = map[string]sceneEventPlan{}
	var result *controlRunPlan
	for _, source := range b.Targets {
		scene, e := q.eventScene(project, b.Spec, source)
		if e != nil {
			return nil, e
		}
		_, plan, pin, e := q.planEventRule(project, id, revision, *b, scene.ID, false)
		if e != nil {
			return nil, sceneDiagnostic(scene.ID, b.Spec.Role, e)
		}
		result = plan
		b.ScenePlans[source] = sceneEventPlan{scene, pin}
	}
	if result == nil {
		return nil, reject(409, "事件来源没有绑定实例")
	}
	b.Plan = selectionHash(b.ScenePlans)
	return result, nil
}
