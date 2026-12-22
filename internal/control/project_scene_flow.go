package control

import (
	"maps"
	"slices"
	"strings"
)

type scenePin struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Mapping  string `json:"mapping"`
}
type sceneSelection struct {
	pin         scenePin
	roles       []sceneRole
	instance    sceneInstance
	grants      map[string]projectGrant
	environment *releaseEnvironment
	server      string
}

func (s *sceneSelection) summary() object {
	if s == nil {
		return nil
	}
	info := object{"id": s.pin.ID, "name": s.instance.Name, "revision": s.pin.Revision, "mapping": s.pin.Mapping}
	if s.environment != nil {
		info["environmentId"] = s.environment.ID
		info["environmentName"] = s.environment.Name
		info["environmentRevision"] = s.environment.Revision
		info["serverId"] = s.server
	}
	return info
}
func sceneRoleID(n object) string {
	for _, key := range []string{"resourceAction", "resourceQuery"} {
		if id := field(obj(n[key]), "roleId"); id != "" {
			return id
		}
	}
	return field(obj(n["start"]), "environmentRoleId")
}
func sceneRolesIn(flow object) []string {
	out := []string{}
	for _, v := range items(flow["nodes"]) {
		if id := sceneRoleID(obj(v)); id != "" {
			out = append(out, id)
		}
	}
	return distinct(out)
}
func (q *request) sceneImpact(project string, plan scenePlan) (object, error) {
	entries := []object{}
	rules := []object{}
	if plan.Changed {
		rows, e := q.rows(`select v.version,v.definition_json from execution_graph_versions v join execution_graphs g on g.id=v.graph_id
 where g.project_id=? and v.operation_plan_version_id is null and v.retired_at is null order by v.version desc`, project)
		if e != nil {
			return nil, e
		}
		for _, row := range rows {
			def, e := unmarshalGraph(field(row, "definition_json"))
			if e != nil {
				return nil, e
			}
			for _, raw := range items(def["flows"]) {
				flow := obj(raw)
				if roles := sceneRolesIn(flow); len(roles) > 0 {
					entries = append(entries, object{"id": flow["id"], "name": flow["name"], "version": row["version"], "roles": roles})
				}
			}
		}
		rows, e = q.rows("select id,revision,settings_json from resource_event_consumers where project_id=? and destination='FLOW' and enabled=1 order by id", project)
		if e != nil {
			return nil, e
		}
		for _, row := range rows {
			settings, e := parseObject(row["settings_json"])
			if e != nil {
				return nil, e
			}
			if at(settings, "rule", "roleId") != nil {
				rules = append(rules, object{"id": row["id"], "revision": row["revision"], "name": at(settings, "rule", "name")})
			}
		}
	}
	return object{"changed": plan.Changed, "rolesChanged": plan.RolesChanged, "affected": plan.Affected, "entries": entries, "eventRules": rules}, nil
}
func (q *request) resolveScene(project, id string, expected *scenePin) (*sceneSelection, error) {
	if !flowPath.MatchString(id) {
		return nil, reject(400, "请选择获准的场景实例")
	}
	set, e := q.sceneSet(project, id)
	if e != nil {
		return nil, e
	}
	rec, ok := set.Instances[id]
	if !ok || !slices.Contains(rec.Users, q.user.ID) {
		return nil, reject(403, "实例不存在或无权使用此实例")
	}
	pin := scenePin{id, rec.Revision, rec.Digest}
	if expected != nil && pin != *expected {
		return nil, reject(409, "场景绑定已变更，旧运行不会改派其他资源")
	}
	cache := q.sceneCache(project)
	digest, _, e := cache.checkInstance(set.Roles, rec.sceneInstance)
	if e != nil {
		return nil, e
	}
	if rec.Digest != digest {
		return nil, reject(409, "场景绑定、授权或成员范围已变化，请核对实例")
	}
	return &sceneSelection{pin: pin, roles: set.Roles, instance: rec.sceneInstance, grants: cache.grants}, nil
}
func (q *request) sceneForFlow(in graphStart, flow object) (*sceneSelection, error) {
	id := field(in.inputs, "sceneId")
	if len(sceneRolesIn(flow)) == 0 && !in.sceneSource {
		if id != "" {
			return nil, reject(400, "此入口没有使用场景角色")
		}
		return nil, nil
	}
	if id == "" {
		return nil, reject(400, "请选择获准的场景实例或为事件指定来源角色")
	}
	if in.retryOf != "" {
		return nil, reject(409, "场景实例需要重新预览，不能从历史自动重试")
	}
	scene, e := q.resolveScene(in.project, id, nil)
	if e != nil {
		return nil, e
	}
	if e = checkSceneFlow(scene.roles, flow); e != nil {
		return nil, e
	}
	start := findObject(items(flow["nodes"]), "type", "START")
	if role := sceneRoleID(start); role != "" {
		b := scene.instance.Bindings[role]
		env, _, err := q.checkRunAccess(q.user.ID, b.Environment, in.flowID, b.Server)
		if err != nil || env.ProjectID != in.project {
			return nil, reject(403, "所选环境、入口或服务器未授权")
		}
		scene.environment = &env
		scene.server = b.Server
	}
	return scene, nil
}

// The graph holds a role and a contract only. No caller-supplied concrete
// grant, selector, node or server can override an instance binding.
func checkSceneFlow(roles []sceneRole, flow object) error {
	set := sceneSet{Roles: roles}
	for _, raw := range items(flow["nodes"]) {
		n := obj(raw)
		id := sceneRoleID(n)
		if id == "" {
			continue
		}
		role, ok := set.role(id)
		if !ok {
			return reject(409, "项目中缺少资源角色 "+id)
		}
		switch n["type"] {
		case "START":
			if role.Kind != "ENVIRONMENT" || len(frozenServerIDs(flow, nil)) != 0 {
				return reject(409, "环境角色要求使用实例提供的执行服务器")
			}
		case "RESOURCE_ACTION":
			cfg := obj(n["resourceAction"])
			intent, e := parseRoleIntent(cfg)
			if e != nil || role.Kind != "NODE" || intent.Capability != role.Capability || !slices.Contains(role.Operations, "CONTROL") && !slices.Contains(role.Operations, "AUTOMATE") {
				return reject(409, "动作能力、版本或用途与角色 "+id+" 不一致")
			}
			for k := range intent.Parameters {
				if role.Inputs[k] == "" {
					return reject(400, "角色 "+id+" 未声明动作输入 "+k)
				}
			}
			for _, r := range items(n["reads"]) {
				if role.Inputs[field(obj(r), "as")] == "" {
					return reject(400, "角色未声明动态参数")
				}
			}
			if k := field(cfg, "outputField"); k != "" && (role.Max != 1 || role.Outputs[k] == "") {
				return reject(400, "角色未声明单设备结果字段")
			}
		case "READ_PROPERTY", "QUERY_METRIC", "QUERY_LOGS":
			cfg := obj(n["resourceQuery"])
			purpose := "READ"
			if n["type"] == "QUERY_LOGS" {
				purpose = "LOG"
			}
			if role.Kind != "NODE" || role.Max != 1 || cfg["grantId"] != nil || cfg["nodeId"] != nil || !slices.Contains(role.Operations, purpose) || purpose == "READ" && role.Outputs[field(cfg, "field")] == "" {
				return reject(409, "请为查询选择已授权且声明输出的单节点角色")
			}
		default:
			return reject(400, "此步骤不支持资源角色")
		}
	}
	return nil
}

func parseRoleIntent(cfg object) (nodeActionIntent, error) {
	if cfg["roleId"] == nil {
		return parseActionIntent(cfg)
	}
	if cfg["grantId"] != nil || cfg["target"] != nil || !nodeKey.MatchString(field(cfg, "roleId")) {
		return nodeActionIntent{}, reject(400, "资源角色不能同时指定具体授权或目标")
	}
	return parseActionFields(cfg, nodeActionIntent{})
}

func (s *sceneSelection) grant(actor, role, purpose, rule, entry string) (sceneBinding, string, error) {
	if s == nil {
		return sceneBinding{}, "", reject(409, "运行缺少场景实例")
	}
	binding := s.instance.Bindings[role]
	grant := ""
	for _, id := range binding.Grants {
		g, ok := s.grants[id]
		if !ok || g.Subject != actor || g.Purpose != purpose || purpose == "AUTOMATE" && (g.Rule != rule || g.Entry != entry) {
			continue
		}
		if grant != "" {
			return binding, "", reject(409, "角色授权不唯一，无法安全选择")
		}
		grant = id
	}
	if grant == "" {
		return binding, "", reject(403, "未获准使用角色 "+role+" 的 "+purpose+" 操作")
	}
	return binding, grant, nil
}
func (s *sceneSelection) resolveStep(n object, actor, purpose, rule, entry string) (object, error) {
	role := sceneRoleID(n)
	if role == "" {
		return n, nil
	}
	b, grant, e := s.grant(actor, role, purpose, rule, entry)
	if e != nil {
		return nil, e
	}
	step := maps.Clone(n)
	if n["type"] == "RESOURCE_ACTION" {
		cfg := maps.Clone(obj(n["resourceAction"]))
		delete(cfg, "roleId")
		cfg["grantId"] = grant
		if b.Node != "" {
			cfg["target"] = object{"nodeId": b.Node}
		} else {
			cfg["target"] = object{"groupId": b.Group}
		}
		step["resourceAction"] = cfg
	} else {
		cfg := maps.Clone(obj(n["resourceQuery"]))
		delete(cfg, "roleId")
		if b.Node == "" {
			return nil, reject(409, "查询角色需要绑定单个节点")
		}
		cfg["grantId"], cfg["nodeId"] = grant, b.Node
		step["resourceQuery"] = cfg
	}
	return step, nil
}
func (s *sceneSelection) query(n object, actor string) (object, error) {
	purpose := "READ"
	if n["type"] == "QUERY_LOGS" {
		purpose = "LOG"
	}
	return s.resolveStep(n, actor, purpose, "", "")
}
func (q *request) restoreScene(project string, pin object) (*sceneSelection, error) {
	if pin["scene"] == nil {
		return nil, nil
	}
	var expected scenePin
	if nodeDecode(pin["scene"], &expected) != nil {
		return nil, grantDenied()
	}
	return q.resolveScene(project, expected.ID, &expected)
}

// Populate the restricted release form only with the actor's own instances
// and environments. In particular this must not expose full project grants.
func (q *request) scopedSceneChoices(c resourceCatalog, scope resourceScope) error {
	for _, p := range c.Projects {
		if !slices.ContainsFunc(p.Flows, func(f resourceFlow) bool { return f.RequiresScene }) {
			continue
		}
		set, e := q.sceneSet(p.ID, "")
		if e != nil {
			return e
		}
		for i := range p.Flows {
			f := &p.Flows[i]
			if !f.RequiresScene {
				continue
			}
			for _, v := range set.Instances {
				if !slices.Contains(v.Users, q.user.ID) {
					continue
				}
				row := object{"id": v.ID, "name": v.Name, "revision": v.Revision}
				if f.EnvironmentRole != "" {
					b, ok := v.Bindings[f.EnvironmentRole]
					if !ok || scope.Restricted && (!slices.Contains(scope.RunEnvironmentIDs, b.Environment) || !slices.Contains(scope.ServerIDs, b.Server)) {
						continue
					}
					if !slices.ContainsFunc(c.Environments, func(env releaseEnvironment) bool {
						return env.ID == b.Environment && env.ProjectID == p.ID && slices.Contains(env.FlowIDs, f.ID) && slices.Contains(env.ServerIDs, b.Server)
					}) {
						continue
					}
					row["environmentId"], row["serverId"] = b.Environment, b.Server
				}
				f.Scenes = append(f.Scenes, row)
			}
			slices.SortFunc(f.Scenes, func(a, b object) int { return strings.Compare(field(a, "id"), field(b, "id")) })
		}
	}
	return nil
}
