package control

import (
	"errors"
	"slices"
	"sync"
)

const (
	agentImageTool     = "manage_image"
	agentComponentTool = "initialize_component"
)

func agentHostSchemas() []object {
	str := object{"type": "string"}
	array := func(item object, maxItems int) object {
		return object{"type": "array", "items": item, "minItems": 1, "maxItems": maxItems, "uniqueItems": true}
	}
	choice := func(v ...string) object { return object{"type": "string", "enum": v} }
	schema := func(props object, required ...string) object {
		return object{"type": "object", "additionalProperties": false, "properties": props, "required": required}
	}
	tool := func(name, desc string, params object) object {
		return object{"type": "function", "function": object{"name": name, "description": desc, "parameters": params}}
	}
	image := schema(object{"serverId": str, "imageId": str, "reference": str}, "serverId", "imageId")
	return []object{
		tool(agentImageTool, "申请操作单个 Docker 镜像，等待人工批准。PULL 指定 references 和 targetServerIds。其余操作指定 images 中的来源服务器和完整镜像 ID。MIGRATE 要求目标服务器，EXPORT 指定导出位置。",
			schema(object{"operation": choice("PULL", "MIGRATE", "EXPORT", "DELETE"), "images": array(image, 1), "references": array(str, 1),
				"targetServerIds": array(str, 20), "registryId": str, "destination": choice("DOWNLOAD", "SERVER_DIRECTORY"), "directory": str}, "operation")),
		tool(agentComponentTool, "先巡检，再申请用内置 v1 方案初始化 Debian 或 Ubuntu 上缺失的组件。等待人工批准。",
			schema(object{"component": choice("docker", "compose", "node", "nginx"), "serverIds": array(str, 10)}, "component", "serverIds")),
	}
}

type agentTaskPlan struct {
	prepared, preview, registry object
	risk                        string
	hosts                       []sshTarget
	component                   agentRepair
	batch                       imageBatch
}

func (q *request) prepareAgentTask(conversation string, c ownedConversation, scopes map[string]proposalScope, tool string, args object) (*agentTaskPlan, error) {
	if tool != "execute_command" && q.api != nil && q.api.MixedAgentTasks {
		return nil, reject(409, "会话镜像和组件任务需要独立运行的 Go 执行器")
	}
	p := &agentTaskPlan{risk: "HIGH"}
	var ids []string
	var err error
	switch tool {
	case "execute_command":
		p.risk = "UNKNOWN"
		p.prepared, p.preview, err = q.prepareAgentCommand(conversation, c, scopes, args)
		return p, err
	case agentComponentTool:
		component := field(args, "component")
		ids, err = fileIDs(args["serverIds"], false)
		if err != nil || len(ids) > 10 || failurePlans[component] == "" || !known(args, "serverIds", "component") {
			return nil, reject(400, "请选择内置初始化组件和 1 至 10 台服务器")
		}
		p.component = agentRepair{component: component, tool: component}
	case agentImageTool:
		if !slices.Contains([]string{"PULL", "MIGRATE", "EXPORT", "DELETE"}, field(args, "operation")) {
			return nil, reject(400, "请在镜像页面审批此类操作")
		}
		// The model cannot supply a delete review, engine identity, credentials
		// or any options beyond the public, operation-specific image schema.
		r := *q
		r.raw = []byte(encode(args))
		p.batch, err = r.imageBatch(args["operation"] == "DELETE")
		if err != nil || len(p.batch.selections) != 1 {
			return nil, reject(400, "请为单个镜像提交完整的操作参数")
		}
		for _, text := range []string{p.batch.directory, p.batch.selections[0].ref} {
			if redactModelText(text, "") != text || secretAssignment.MatchString(text) || privateCommandText.MatchString(text) {
				return nil, reject(400, "请勿在镜像操作中填写明文凭据")
			}
		}
		ids = slices.Clone(p.batch.targets)
		if source := p.batch.selections[0].server; source != "" {
			ids = distinct(append(ids, source))
		}
	default:
		return nil, reject(403, "未授权的任务类型")
	}
	if !slices.Contains([]string{"CONFIRM", "FULL_CONTROL"}, c.mode) || c.page != nil && c.page["kind"] != "COMMAND_TARGETS" {
		return nil, reject(403, "当前会话不能创建此类提案")
	}
	slices.Sort(ids)
	for _, id := range ids {
		if c.page != nil && !slices.Contains(items(c.page["serverIds"]), any(id)) {
			return nil, reject(403, "操作超出当前页面选择的服务器范围")
		}
	}
	allowed, err := proposalVisible(preparedProposal{Action: tool, ServerIDs: ids, ProjectID: c.project}, scopes, q.user.Role, c.mode, true)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, reject(403, "当前授权不允许操作此目标")
	}
	p.hosts, err = q.sshTargets(ids)
	if err != nil {
		return nil, err
	}
	preview, err := targetPreview(p.hosts, nil)
	if err != nil {
		return nil, err
	}
	p.preview = object{"targetCount": len(ids), "targets": preview["targets"]}
	if tool == agentComponentTool {
		if err := checkToolScope(scopes, inspectTool, c.project, ids, nil); err != nil {
			return nil, err
		}
		if err := q.repairPlan(&p.component); err != nil {
			return nil, err
		}
		// Manual initialization accepts a partial Node installation. Keep
		// unattended repairs tied to the single executable that failed.
		if p.component.component == "node" {
			obj(p.component.steps[0])["command"] = repairPreflight("node-or-npm")
		}
		p.preview["component"], p.preview["planId"] = p.component.component, failurePlans[p.component.component]
		p.preview["version"], p.preview["summary"], p.preview["steps"] = 1, p.component.name, p.component.steps
		args = object{"component": p.component.component, "serverIds": ids}
	} else {
		b := p.batch
		s := b.selections[0]
		p.preview["operation"], p.preview["reference"] = b.operation, s.ref
		if s.server != "" {
			p.preview["sourceServerId"], p.preview["imageId"] = s.server, s.id
		}
		if b.destination != "" {
			p.preview["destination"] = b.destination
		}
		if b.directory != "" {
			p.preview["directory"] = b.directory
		}
		if b.registry != "" {
			p.registry, err = b.registrySnapshot(q, false)
			if err != nil {
				return nil, err
			}
			row, err := q.registryRow(b.registry, false)
			if err != nil {
				return nil, err
			}
			p.preview["registry"] = row["name"]
		}
	}
	p.prepared = object{"action": tool, "conversationId": conversation, "projectId": nullText(c.project), "serverIds": ids, "payload": args,
		"bindingsHash": selectionHash([]any{p.hosts, p.registry, p.component.version})}
	return p, nil
}

// A probe is held only for this request. On replay the approved task is
// returned in the first transaction, without opening an SSH connection.
type agentHostProbe struct {
	plan    *agentTaskPlan
	binding string
	review  imageReview
	guard   func(*request) error
}

func (*agentHostProbe) Error() string { return "需要复核目标服务器" }

func (p *agentTaskPlan) pending(q *request, id, snapshot string) error {
	conversation := field(p.prepared, "conversationId")
	var resources string
	err := q.row(`select c.resources_json from ai_action_proposals p join ai_conversations c on c.id=p.conversation_id and c.user_id=p.created_by
		where p.id=? and p.created_by=? and p.conversation_id=? and p.status='PENDING' and p.expires_at>? and p.policy_snapshot_json=?`,
		id, q.user.ID, conversation, now(), snapshot).Scan(&resources)
	if err != nil {
		return reject(409, "巡检前提案已变化")
	}
	c, err := q.ownedConversation(conversation)
	if err != nil {
		return err
	}
	access, err := q.historyGrants(c.page, c.project)
	if err != nil {
		return err
	}
	if commandGrant(id, c, access.key, resources, p.prepared, p.preview) != snapshot {
		return reject(409, "巡检前授权已变化")
	}
	return nil
}

func (p *agentTaskPlan) probe(q *request, guard func(*request) error) error {
	binding := selectionHash([]any{p.prepared, p.preview})
	if q.agentProbe == nil {
		return &agentHostProbe{plan: p, binding: binding, guard: guard}
	}
	if binding != q.agentProbe.binding {
		return reject(409, "巡检期间目标、凭据或提案已变化")
	}
	if p.batch.operation != "" {
		v := q.agentProbe.review
		hash := selectionHash([]any{v.engines, v.digest})
		if old, ok := p.prepared["inspection"]; ok && old != hash {
			return reject(409, "镜像、保护状态或 Docker 引擎已变化")
		}
		p.prepared["inspection"] = hash
	}
	return nil
}

func (q *request) agentProposalTransaction(attempt func() (any, error)) (any, error) {
	result, err := attempt()
	var probe *agentHostProbe
	if !errors.As(err, &probe) {
		return result, err
	}
	if q.tx != nil || q.agentProbe != nil {
		return nil, reject(409, "无法在事务中巡检服务器")
	}
	p := probe.plan
	// Waiting for a connection slot or completing a handshake can outlive
	// the actor's grant. Re-check on the read-only transport as well.
	r := *q
	r.sshGuard = func() error {
		_, err := readSnapshot(operator, func(s *request) (any, error) {
			if err := probe.guard(s); err != nil {
				return nil, err
			}
			return s.checkedImageTargets(p.hosts, false)
		})(q)
		return err
	}
	if p.batch.operation != "" {
		probe.review, err = p.batch.captureHosts(&r, p.hosts)
		if err != nil {
			return nil, err
		}
		if p.batch.operation == "DELETE" && !probe.review.canDelete {
			return nil, reject(409, "镜像已受保护、被引用或已变化")
		}
	} else {
		for i := 0; i < len(p.hosts); i += 4 {
			var group sync.WaitGroup
			batch := p.hosts[i:min(i+4, len(p.hosts))]
			valid := make([]bool, len(batch))
			for j, t := range batch {
				group.Go(func() {
					facts := obj(r.inspectAgentHost(t)["facts"])
					valid[j] = p.component.verifiedFacts(facts)
					if !valid[j] && p.component.component == "node" {
						npm := p.component
						npm.tool = "npm"
						valid[j] = npm.verifiedFacts(facts)
					}
				})
			}
			group.Wait()
			if slices.Contains(valid, false) {
				return nil, reject(409, "目标系统、包管理状态或缺失组件未通过初始化检查")
			}
		}
	}
	q.agentProbe = probe
	defer func() { q.agentProbe = nil }()
	return attempt()
}
