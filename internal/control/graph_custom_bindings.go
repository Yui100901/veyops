package control

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/graphdraft"
	"github.com/google/uuid"
)

// The positional parameter keys are stable within a template revision. An
// external project receives only those keys, never the original resource IDs.
// Traverse the typed fields explicitly so literal text is never substituted.
type templateBinder struct {
	bindings, kinds object
	resourceKeys    []string
	local           bool
	parameters      []object
	seen            map[[2]string]object
	sourceRepos     map[[2]string]string
	targetRoots     map[string]string
}

func (b *templateBinder) bind(kind, role, label, initial string) string {
	key := [2]string{kind, role}
	param := b.seen[key]
	if param == nil {
		id := fmt.Sprintf("p%d", len(b.parameters)+1)
		param = object{"id": id, "kind": kind, "label": label}
		if (b.local && kind != "UPSTREAM") || kind == "BRANCH" {
			param["default"] = initial
		}
		if kind == "DEFINITION" {
			param["artifactKind"] = b.kinds[initial]
		}
		b.parameters = append(b.parameters, param)
		b.seen[key] = param
	}
	return field(b.bindings, field(param, "id"))
}

func (b *templateBinder) resource(o object, key, kind, label string) {
	if old := field(o, key); old != "" {
		o[key] = b.bind(kind, old, label, old)
	}
}

func (b *templateBinder) remap(canvas object, rules []any, requestID uuid.UUID) {
	b.sourceRepos = map[[2]string]string{}
	b.targetRoots = map[string]string{}
	ids := map[string]string{}
	starts := map[string]string{}
	refs := map[string]string{}
	for _, raw := range items(canvas["nodes"]) {
		n := obj(raw)
		id, name := field(n, "id"), field(n, "name")
		ids[id] = "tpl-" + uuid.NewSHA1(requestID, []byte(id)).String()
		start := obj(n["start"])
		execution := obj(start["execution"])
		if initial := field(execution, "serverId"); initial != "" {
			// A single server can play both roles in the original source. Leave the
			// build and deployment entries independently assignable when reusing it.
			execution["serverId"] = b.bind("SERVER", id+"/0", name+" · 执行服务器", initial)
		}
		// FIXED with no selected hosts is an editable placeholder. An omitted
		// selection still means that the operator chooses hosts at run time.
		if hosts, fixed := execution["serverIds"].([]any); fixed && len(hosts) == 0 {
			execution["serverIds"] = []any{""}
		}
		for i, v := range items(execution["serverIds"]) {
			old, _ := v.(string)
			items(execution["serverIds"])[i] = b.bind("SERVER", fmt.Sprintf("%s/%d", id, i), fmt.Sprintf("%s · 执行服务器 %d", name, i+1), old)
		}
		for _, v := range items(start["sources"]) {
			source := obj(v)
			repo := field(source, "repositoryId")
			b.sourceRepos[[2]string{ids[id], field(source, "id")}] = repo
			role := repo
			if repo == "" {
				role = id + "/" + field(source, "id")
			}
			source["repositoryId"] = b.bind("REPOSITORY", role, name+" · 仓库 "+field(source, "id"), repo)
			for _, m := range items(source["submodules"]) {
				b.resource(obj(m), "repositoryId", "REPOSITORY", name+" · 子模块 "+field(obj(m), "path"))
			}
			ref := obj(source["ref"])
			if ref == nil {
				if branch := b.bind("BRANCH", role+"/", name+" · 分支（留空用默认分支）", ""); branch != "" {
					source["ref"] = object{"kind": "BRANCH", "value": branch}
				}
			} else if ref["kind"] == "BRANCH" {
				branch := field(ref, "value")
				next := b.bind("BRANCH", role+"/"+branch, name+" · 分支", branch)
				refs[id+"/"+field(source, "id")+"/refs/heads/"+branch] = "refs/heads/" + next
				ref["value"] = next
			}
		}
		if release := obj(start["release"]); release != nil {
			old := field(release, "serviceId")
			role := old
			if role == "" {
				role = id
			}
			release["serviceId"] = b.bind("SERVICE", role, name+" · 服务", old)
		}
		b.resource(start, "environmentSetId", "SET", name+" · 变量集合")
		for _, key := range []string{"environmentEntries", "variables"} {
			for i, entry := range items(start[key]) {
				variable := obj(entry)
				slot := fmt.Sprintf("%s/%d", id, i)
				if variable["kind"] == "SET" {
					old := field(variable, "environmentSetId")
					group := old
					if group == "" {
						group = slot
					}
					variable["environmentSetId"] = b.bind("SET", group, name+" · 变量集合", old)
				} else if key == "variables" || variable["kind"] == "VARIABLE" {
					label := name + " · " + field(variable, "key")
					if variable["value"] != nil {
						variable["value"] = b.bind("PLAIN", slot, label+"（普通变量）", "")
					} else {
						variable["credentialId"] = b.bind("CREDENTIAL", slot, label+"（凭据）", "")
					}
				}
			}
		}
		for _, set := range []object{start, obj(n["finish"])} {
			for i, v := range items(set["artifacts"]) {
				a := obj(v)
				b.resource(a, "artifactDefinitionId", "DEFINITION", fmt.Sprintf("%s · 产物 %d", name, i+1))
				b.resource(a, "artifactId", "VERSION", name+" · 固定版本")
				b.resource(a, "pushRegistryId", "REGISTRY", name+" · 镜像仓库")
			}
		}
	}
	for _, v := range items(canvas["nodes"]) {
		n := obj(v)
		n["id"] = ids[field(n, "id")]
		for _, v := range items(at(n, "finish", "artifacts")) {
			if a := obj(v); a["buildNodeId"] != nil {
				a["buildNodeId"] = ids[field(a, "buildNodeId")]
			}
		}
	}
	for _, v := range items(canvas["edges"]) {
		e := obj(v)
		e["from"], e["to"] = ids[field(e, "from")], ids[field(e, "to")]
	}
	for _, v := range items(canvas["endpoints"]) {
		p := obj(v)
		starts[field(p, "startId")] = ids[field(p, "startId")]
		p["startId"], p["endId"] = ids[field(p, "startId")], ids[field(p, "endId")]
	}
	for _, v := range rules {
		r := obj(v)
		flow := field(r, "flowId")
		r["flowId"] = ids[flow]
		if r["kind"] == "UPSTREAM" {
			old := field(r, "upstreamFlowId")
			if up := starts[old]; up != "" {
				r["upstreamFlowId"] = up
			} else {
				r["upstreamFlowId"] = b.bind("UPSTREAM", old, field(r, "name")+" · 外部上游", "")
			}
		}
		b.resource(r, "repositoryId", "REPOSITORY", field(r, "name")+" · 触发仓库")
		if ref := refs[flow+"/"+field(r, "sourceId")+"/"+field(r, "ref")]; ref != "" {
			r["ref"] = ref
		}
	}
}

func (q *request) templateOptions(kind string, stored object) ([]object, error) {
	switch kind {
	case "REPOSITORY":
		return q.rows("select r.id,r.name,r.updated_at,r.clone_url,r.default_branch,r.credential_id,c.nonce from repositories r left join credentials c on c.id=r.credential_id where r.project_id=? and r.archived_at is null and (r.credential_id is null or c.status='ACTIVE') order by r.name,r.id", q.graphProject())
	case "SERVICE":
		return q.rows("select id,name,revision,runtime_name from services where project_id=? and archived_at is null order by name,id", q.graphProject())
	case "SET":
		return q.rows("select id,name,revision from project_environment_sets where project_id=? and archived_at is null order by name,id", q.graphProject())
	case "DEFINITION":
		return q.rows("select id,name,kind,slug,relative_path,updated_at from project_artifact_definitions where project_id=? order by name,id", q.graphProject())
	case "VERSION":
		return q.rows(`select id,coalesce(artifact_name,artifact_type) || ' · ' || id as name,artifact_definition_id as "definitionId" from artifacts where project_id=? and lifecycle_state='ACTIVE' and temporary_root_id is null and pruned_at is null and archive_deleted_at is null order by created_at desc`, q.graphProject())
	case "SERVER":
		return q.rows(`select s.id,s.name,s.host,s.port,s.username,s.credential_id,s.host_key_fingerprint,c.nonce from servers s join credentials c on c.id=s.credential_id where s.is_active=1 and s.host_key_fingerprint is not null and s.host_key_fingerprint<>'' and c.status='ACTIVE' and c.type in ('SSH_PASSWORD','SSH_KEY') order by s.name,s.id`)
	case "CREDENTIAL":
		if q.user.Role != "ADMIN" {
			return nil, reject(403, "模板中的凭据需要管理员重新绑定")
		}
		return q.rows("select id,name,nonce from credentials where status='ACTIVE' and type in " + externalVariableTypes + " order by name,id")
	case "REGISTRY":
		return q.rows("select r.id,r.name,r.registry_url,r.credential_id,c.nonce from registries r left join credentials c on c.id=r.credential_id where r.credential_id is null or c.status='ACTIVE' order by r.name,r.id")
	case "UPSTREAM":
		entries := []object{}
		for _, flow := range items(stored["flows"]) {
			entries = append(entries, selectFields(obj(flow), "id", "name"))
		}
		return entries, nil
	default:
		return nil, reject(400, "模板参数类型无效")
	}
}

func (q *request) templateBindings(b *templateBinder, stored object) (object, []string, error) {
	options := object{}
	stamps := map[[2]string]string{}
	problems := []string{}
	if len(b.bindings) > len(b.parameters) {
		return nil, nil, reject(400, "模板参数已变化，请刷新后重新绑定")
	}
	for _, p := range b.parameters {
		key, kind, label := field(p, "id"), field(p, "kind"), field(p, "label")
		val, ok := b.bindings[key].(string)
		if kind == "PLAIN" {
			if !ok || checkTemplateText(val) != nil {
				problems = append(problems, label+" 需要重新填写，敏感值请使用凭据")
			}
			continue
		}
		if kind == "BRANCH" {
			if !ok || !(val == "" && p["default"] == "") && !validRef(val) {
				problems = append(problems, label+" 需要有效的 Git 分支")
			}
			continue
		}
		if options[kind] == nil {
			rows, err := q.templateOptions(kind, stored)
			if err != nil {
				return nil, nil, err
			}
			// The receipt tracks only selected resources. Never expose host
			// fingerprints, credential revisions or repository URLs in the picker.
			for i, row := range rows {
				if kind == "REPOSITORY" {
					b.targetRoots[field(row, "id")] = graphCheckoutDirectory(field(row, "clone_url"))
				}
				stamps[[2]string{kind, field(row, "id")}] = selectionHash(row)
				rows[i] = selectFields(row, "id", "name", "kind", "definitionId")
			}
			options[kind] = rows
		}
		if !ok || !slices.ContainsFunc(options[kind].([]object), func(r object) bool { return r["id"] == val && (kind != "DEFINITION" || r["kind"] == p["artifactKind"]) }) {
			problems = append(problems, label+" 请选择有效且类型匹配的目标")
		} else {
			b.resourceKeys = append(b.resourceKeys, stamps[[2]string{kind, val}])
		}
	}
	return options, problems, nil
}

func (q *request) useCustomTemplate(apply bool) (any, error) {
	body, err := q.body("expectedRevision", "templateRevision", "bindings", "requestId", "previewKey")
	if err != nil {
		return nil, err
	}
	project, source := q.graphProject(), q.templateSource()
	requestID, err := uuid.Parse(field(body, "requestId"))
	if err != nil || requestID == uuid.Nil {
		return nil, reject(400, "请提供操作标识")
	}
	if apply {
		if err = q.graphLock(); err != nil {
			return nil, err
		}
		if _, err = q.exec("update projects set updated_at=updated_at where id=? and deleted_at is null", project); err != nil {
			return nil, err
		}
	}
	row, err := q.graphRow()
	if err != nil {
		return nil, err
	}
	t, err := q.customTemplate(source)
	if err != nil {
		return nil, err
	}
	if t["revision"] != body["templateRevision"] {
		return nil, reject(409, "模板已更新，请重新预览")
	}
	rules := items(t["triggers"])
	if len(rules) > 0 && q.user.Role != "ADMIN" {
		return nil, reject(403, "采用带触发器的模板需要管理员权限")
	}
	receipt := "graph-template-apply:" + project + ":" + q.user.ID + ":" + requestID.String()
	digest := selectionHash([]any{source, t["id"], body})
	if apply {
		var raw string
		err := q.row("select value_json from system_settings where key=?", receipt).Scan(&raw)
		if err == nil {
			result, err := parseObject(raw)
			if err != nil {
				return nil, err
			}
			if result["digest"] != digest {
				return nil, reject(409, "请勿将同一操作标识用于不同模板或配置")
			}
			return result["applied"], nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if err = checkGraphRevision(row, body); err != nil {
		return nil, err
	}
	stored, err := unmarshalGraph(field(row, "draft_json"))
	if err != nil {
		return nil, err
	}
	if graphdraft.PresentStored(stored) || at(stored, "canvas", "model") != "FLOW_V2" {
		return nil, reject(409, "请先复核并保存项目草稿")
	}
	fragment := obj(t["canvas"])
	binder := &templateBinder{bindings: obj(body["bindings"]), kinds: obj(t["artifactKinds"]), local: project == source, parameters: []object{}, seen: map[[2]string]object{}}
	binder.remap(fragment, rules, requestID)
	var linked []object
	for _, v := range rules {
		linked = append(linked, obj(v))
	}
	defaultLinkedSources(fragment, linked)
	options, problems, err := q.templateBindings(binder, stored)
	if err != nil {
		return nil, err
	}
	preview := object{"parameters": binder.parameters, "options": options, "problems": problems}
	if len(problems) > 0 {
		if apply {
			return nil, reject(400, strings.Join(problems, "；"))
		}
		return preview, nil
	}
	if err = binder.rebaseCheckoutPaths(fragment, obj(t["checkoutRoots"])); err != nil {
		return nil, err
	}
	def, issues, err := q.compileGraphCandidate(object{"canvas": fragment}, true)
	if err != nil {
		return nil, err
	}
	if len(issues) > 0 {
		return nil, graphCandidateRejected(issues[0])
	}
	def["flows"] = append(items(def["flows"]), items(stored["flows"])...)
	for _, v := range rules {
		rule := obj(v)
		rule["draftRevision"] = body["expectedRevision"]
		r, _, err := q.configureGraphRule(rule, row, def, project, "", false, now())
		if err != nil {
			return nil, err
		}
		if err = q.checkDraftDependency(r, def); err != nil {
			return nil, reject(400, "请核对「"+r.name+"」的上游、触发条件与产物来源")
		}
	}
	key := selectionHash([]any{project, source, t["revision"], row["revision"], fragment, rules, binder.resourceKeys})
	if !apply {
		preview["canvas"], preview["triggers"], preview["previewKey"] = fragment, rules, key
		return preview, nil
	}
	if body["previewKey"] != key {
		return nil, reject(409, "模板、绑定资源或草稿已变化，请重新预览")
	}
	result, err := q.appendTemplateFragment(row, fragment, rules)
	if err != nil {
		return nil, err
	}
	if _, err = q.exec("insert into system_settings(key,value_json,updated_at) values(?,?,?)", receipt, encode(object{"digest": digest, "applied": result}), now()); err != nil {
		return nil, err
	}
	if _, err = q.exec("delete from system_settings where key like 'graph-template-apply:%' and updated_at<?", now()-86400000); err != nil {
		return nil, err
	}
	return result, q.audit("execution_graph.template_apply", "graph_template", t["id"], object{"projectId": project, "sourceProjectId": source, "revision": result["revision"], "startId": result["startId"]})
}
