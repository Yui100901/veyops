package control

import (
	"fmt"
	"github.com/Yui100901/veyops/internal/flowsteps"
	"slices"
	"strings"
)

type sceneSource struct{ Role, Node string }
type scenePlan struct {
	Instances             map[string]sceneInstance
	Digests               map[string]string
	Sources               map[string][]sceneSource
	Affected              []string
	Changed, RolesChanged bool
}
type sceneCache struct {
	q       *request
	project string
	envs    map[string]releaseEnvironment
	grants  map[string]projectGrant
	actors  map[string]string
}

func (q *request) sceneCache(project string) *sceneCache {
	return &sceneCache{q: q, project: project, grants: map[string]projectGrant{}, actors: map[string]string{}}
}

func (q *request) validateSceneRole(role sceneRole) error {
	invalid := reject(400, "请核对角色标识、名称、数量范围或允许的操作")
	if !nodeKey.MatchString(role.ID) || !validText(strings.TrimSpace(role.Name), 1, 100) || !validTriggerText(role.Name, 100) || role.Min < 1 || role.Max < role.Min || role.Max > 100 || len(role.Operations) == 0 || len(distinct(role.Operations)) != len(role.Operations) {
		return invalid
	}
	if role.Kind == "ENVIRONMENT" {
		if !slices.Equal(role.Operations, []string{"DEPLOY"}) || role.Max != 1 || role.Capability != (nodeCapabilityRef{}) || len(role.Inputs)+len(role.Outputs) > 0 {
			return invalid
		}
		ws, e := q.workspaceState(q.graphProject())
		if e != nil {
			return e
		}
		if !ws.Delivery {
			return reject(409, "环境角色需要项目启用交付配置")
		}
		return nil
	}
	if role.Kind != "NODE" || !q.api.Plan.Has("nodes") {
		return invalid
	}
	c, e := q.nodeCapability(role.Capability.ID, role.Capability.Version)
	if e != nil || c.Builtin || c.State != "PUBLISHED" {
		return reject(409, "角色所需的能力或版本未发布")
	}
	for _, op := range role.Operations {
		switch op {
		case "CONTROL", "AUTOMATE":
			if c.Direction != "ACTION" || role.Max > 1 && !c.Batch || op == "AUTOMATE" && !c.Policy.Automation {
				return reject(409, "角色操作与能力的控制、群控或自动化策略冲突")
			}
		case "READ", "LOG", "SUBSCRIBE":
			if c.Direction != "REPORT" {
				return reject(409, "上报角色必须使用上报能力")
			}
		default:
			return invalid
		}
	}
	check := func(fields []nodeField, declared map[string]string, require bool) bool {
		known := map[string]bool{}
		for _, f := range fields {
			if require && f.Required && f.Default == nil && declared[f.Key] == "" {
				return false
			}
			if typ, ok := declared[f.Key]; ok {
				if !flowsteps.PublicKey(f.Key) || typ != f.Type {
					return false
				}
				known[f.Key] = true
			}
		}
		return len(known) == len(declared)
	}
	if c.Direction == "REPORT" {
		if len(role.Inputs) != 0 || !check(c.Fields, role.Outputs, false) {
			return reject(400, "上报角色的输出类型与能力不一致")
		}
	} else if !check(c.Fields, role.Inputs, true) || !check(c.Result, role.Outputs, false) {
		return reject(400, "角色缺少必需输入或输入输出类型与能力不一致")
	}
	return nil
}

func (c *sceneCache) resolveGrant(id string) (projectGrant, error) {
	if g, ok := c.grants[id]; ok {
		return g, nil
	}
	if id == "" {
		return projectGrant{}, grantDenied()
	}
	gs, e := c.q.grants(c.project, id)
	if e != nil {
		return projectGrant{}, e
	}
	if len(gs) != 1 || c.q.liveGrant(gs[0]) != nil {
		return projectGrant{}, reject(403, "授权不在项目中、未生效或目标和版本已变化")
	}
	c.grants[id] = gs[0]
	return gs[0], nil
}

func (c *sceneCache) environment(b sceneBinding) (releaseEnvironment, error) {
	if b.Environment == "" || b.Server == "" || b.Group != "" || b.Node != "" || len(b.Grants) != 0 {
		return releaseEnvironment{}, reject(400, "请选择发布环境及其执行服务器")
	}
	if c.envs == nil {
		envs, e := c.q.releaseEnvironments()
		if e != nil {
			return releaseEnvironment{}, e
		}
		c.envs = map[string]releaseEnvironment{}
		for _, env := range envs {
			if env.ProjectID == c.project {
				c.envs[env.ID] = env
			}
		}
	}
	env, ok := c.envs[b.Environment]
	if !ok || !slices.Contains(env.ServerIDs, b.Server) {
		return env, reject(403, "服务器不属于当前项目的发布环境")
	}
	return env, nil
}

// A group subscription may cover a single sensor in each room. An action
// must match the exact grant target, never a subset of a larger group.
func (c *sceneCache) binding(role sceneRole, b sceneBinding, users []string) ([]string, []any, error) {
	if role.Kind == "ENVIRONMENT" {
		env, e := c.environment(b)
		return nil, []any{env.Revision}, e
	}
	if (b.Group == "") == (b.Node == "") || b.Environment != "" || b.Server != "" || len(b.Grants) == 0 || len(b.Grants) > 128 {
		return nil, nil, reject(400, "角色应绑定单个节点或完整节点组，并选择匹配的授权")
	}
	var nodes []string
	var proofs []any
	keys := map[[4]string]bool{}
	provided := map[string]bool{}
	for _, id := range b.Grants {
		g, e := c.resolveGrant(id)
		if e != nil {
			return nil, nil, e
		}
		if !slices.Contains(users, g.Subject) || !slices.Contains(role.Operations, g.Purpose) {
			return nil, nil, reject(403, "授权主体或用途超出实例范围")
		}
		if g.Capability != role.Capability {
			return nil, nil, reject(409, "角色与实际授权的能力或版本不一致")
		}
		k := [4]string{g.Subject, g.Purpose, g.Entry, g.Rule}
		if keys[k] {
			return nil, nil, reject(409, "同一成员、用途与来源匹配多个授权")
		}
		keys[k] = true
		provided[g.Purpose] = true
		if b.Node != "" {
			if !slices.Contains(g.Targets, b.Node) || (g.Purpose == "CONTROL" || g.Purpose == "AUTOMATE") && (g.Ref.Kind != "NODE" || g.Ref.ID != b.Node) {
				return nil, nil, grantDenied()
			}
			nodes = []string{b.Node}
		} else {
			if g.Ref.Kind != "NODE_GROUP" || g.Ref.ID != b.Group {
				return nil, nil, grantDenied()
			}
			nodes = g.Targets
		}
		proofs = append(proofs, []any{g.ID, g.Revision, g.MemberRevision})
	}
	if len(nodes) < role.Min || len(nodes) > role.Max {
		return nil, nil, reject(409, fmt.Sprintf("角色 %s 需要 %d 至 %d 个节点，当前为 %d", role.Name, role.Min, role.Max, len(nodes)))
	}
	for _, op := range role.Operations {
		if !provided[op] {
			return nil, nil, reject(403, "角色缺少 "+op+" 授权")
		}
	}
	return nodes, proofs, nil
}
func (c *sceneCache) checkInstance(roles []sceneRole, inst sceneInstance) (string, []sceneSource, error) {
	if !flowPath.MatchString(inst.ID) || !validText(strings.TrimSpace(inst.Name), 1, 100) || !validTriggerText(inst.Name, 100) || len(inst.Users) == 0 || len(inst.Users) > 100 || len(distinct(inst.Users)) != len(inst.Users) {
		return "", nil, reject(400, "实例标识、名称或获准成员无效")
	}
	if len(inst.Bindings) != len(roles) {
		return "", nil, reject(400, "实例 "+inst.ID+" 缺少必需角色或多出未定义的绑定")
	}
	var sources []sceneSource
	var basis []any
	for _, user := range inst.Users {
		if c.actors[user] == "" {
			actor, rev, e := c.q.grantActor(c.project, user)
			if e != nil || actor.Role == "VIEWER" {
				return "", nil, reject(403, "实例成员缺少项目操作权限")
			}
			c.actors[user] = rev
		}
		basis = append(basis, c.actors[user])
	}
	for _, role := range roles {
		b, ok := inst.Bindings[role.ID]
		if !ok {
			return "", nil, reject(400, "实例 "+inst.ID+" 缺少角色 "+role.ID)
		}
		targets, proofs, e := c.binding(role, b, inst.Users)
		if e != nil {
			return "", nil, sceneDiagnostic(inst.ID, role.ID, e)
		}
		basis = append(basis, []any{targets, proofs})
		if slices.Contains(role.Operations, "SUBSCRIBE") {
			for _, id := range targets {
				sources = append(sources, sceneSource{role.ID, id})
			}
		}
	}
	return selectionHash([]any{inst, roles, basis}), sources, nil
}
func sceneDiagnostic(id, role string, err error) error {
	if e, ok := err.(*problem); ok {
		return reject(e.status, "实例 "+id+" · "+role+" · "+e.message)
	}
	return err
}

func (q *request) prepareScenes(project string, old sceneSet, spec sceneSpec) (scenePlan, error) {
	plan := scenePlan{Instances: map[string]sceneInstance{}, Digests: map[string]string{}, Sources: map[string][]sceneSource{}, Affected: []string{}, RolesChanged: selectionHash(spec.Roles) != selectionHash(old.Roles)}
	seen := map[string]bool{}
	for _, role := range spec.Roles {
		if seen[role.ID] {
			return plan, reject(409, "角色标识重复")
		}
		if e := q.validateSceneRole(role); e != nil {
			return plan, e
		}
		seen[role.ID] = true
	}
	sources := map[sceneSource]string{}
	c := q.sceneCache(project)
	for _, inst := range spec.Instances {
		if _, ok := plan.Instances[inst.ID]; ok {
			return plan, reject(409, "实例标识重复")
		}
		digest, ids, e := c.checkInstance(spec.Roles, inst)
		if e != nil {
			return plan, e
		}
		for _, source := range ids {
			if other := sources[source]; other != "" {
				return plan, reject(409, "事件来源归属不唯一，请检查实例 "+other+" 与 "+inst.ID+" 的角色 "+source.Role)
			}
			sources[source] = inst.ID
		}
		plan.Sources[inst.ID] = ids
		plan.Instances[inst.ID] = inst
		plan.Digests[inst.ID] = digest
		if digest != old.Instances[inst.ID].Digest {
			plan.Affected = append(plan.Affected, inst.ID)
		}
	}
	for id := range old.Instances {
		if _, ok := plan.Instances[id]; !ok {
			plan.Affected = append(plan.Affected, id)
		}
	}
	slices.Sort(plan.Affected)
	plan.Changed = plan.RolesChanged || len(plan.Affected) > 0
	return plan, nil
}
